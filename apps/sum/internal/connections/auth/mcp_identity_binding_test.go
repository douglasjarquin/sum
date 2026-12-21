package auth

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// Distinctive returned identifiers, so a byte scan of durable state finds
// them only if something stored them.
const (
	returnedMember    = "member-9b1c7e"
	returnedWorkspace = "workspace-4d2a6f"
)

func unboundSpec(spec *store.ConnectionSpec) {
	spec.AccountID = ""
	spec.WorkspaceID = ""
	spec.WorkspaceLabel = ""
}

func returnedIdentity(f *mcpauthtest.Fake) {
	f.Identity = map[string]any{"user_id": returnedMember, "workspace_id": returnedWorkspace, "workspace_name": "Operations HQ"}
}

// distinctIdentity returns identifiers no other subtest sharing the store
// uses, so a byte scan attributes any hit to this subtest.
func distinctIdentity(tag string) func(*mcpauthtest.Fake) {
	return func(f *mcpauthtest.Fake) {
		f.Identity = map[string]any{"user_id": returnedMember + "-" + tag, "workspace_id": returnedWorkspace + "-" + tag, "workspace_name": "Operations HQ"}
	}
}

func (f hostedFixture) completeWith(t *testing.T, started StartResult, query url.Values, confirmation string) (*store.IdentityBinding, error) {
	t.Helper()
	return f.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: f.connection.ConnectionID, AttemptID: started.AttemptID, State: query.Get("state"), Code: query.Get("code"), Issuer: query.Get("iss"), IdentityConfirmation: confirmation})
}

func (f hostedFixture) inspect(t *testing.T) store.Connection {
	t.Helper()
	connection, err := f.store.InspectConnection(t.Context(), f.connection.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	return connection
}

// assertNothingStored proves that no durable file under the fixture's state
// root (database, WAL, custody) holds the returned identifiers or any token
// the fake issued, and that the connection is still unbound without a
// credential.
func assertNothingStored(t *testing.T, state hostedState, f hostedFixture) {
	t.Helper()
	connection := f.inspect(t)
	if !store.ConnectionUnbound(connection) {
		t.Fatalf("connection was bound before confirmation: %+v", connection)
	}
	if got := f.manager.CredentialState(t.Context(), f.connection.ConnectionID); got != StateUnavailable {
		t.Fatalf("credential stored before confirmation: %s", got)
	}
	needles := f.fake.IssuedSecrets()
	for _, member := range []string{"user_id", "workspace_id"} {
		// An id the fake returned empty or null leaves nothing to find.
		if id, _ := f.fake.Identity[member].(string); id != "" {
			needles = append(needles, id)
		}
	}
	err := filepath.WalkDir(state.root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		for _, needle := range needles {
			if bytes.Contains(body, []byte(needle)) {
				t.Errorf("%s holds %q before confirmation", filepath.Base(path), needle)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHostedMCPUnboundConnectionBindsOnlyAfterConfirmation(t *testing.T) {
	state := newHostedState(t)
	t.Run("completion without a confirmation mode is refused before the attempt is used", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, returnedIdentity, unboundSpec)
		started := fixture.start(t, false)
		query := fixture.authorize(t, started)
		if _, err := fixture.completeWith(t, started, query, ""); !errors.Is(err, ErrIdentityConfirmationRequired) {
			t.Fatalf("unbound completion without a mode: %v", err)
		}
		if len(fixture.fakeRequests("/token")) != 0 {
			t.Fatal("a refused completion reached the token endpoint")
		}
		binding, err := fixture.completeWith(t, started, query, IdentityConfirmAccept)
		if err != nil || binding == nil || binding.State != store.IdentityBindingBound {
			t.Fatalf("the same attempt with --accept-identity: %+v %v", binding, err)
		}
	})
	t.Run("the browser landing on the loopback leaves the attempt for the terminal", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, returnedIdentity, unboundSpec)
		started := fixture.start(t, false)
		redirect, err := fixture.fake.Authorize(started.AuthorizationURL)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.Get(redirect.String())
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "sum connections oauth complete "+fixture.connection.ConnectionID+" --attempt-id "+started.AttemptID+" --redirect-url-stdin") {
			t.Fatalf("loopback page for an unbound connection: %d %s", response.StatusCode, body)
		}
		if strings.Contains(string(body), returnedMember) || len(fixture.fakeRequests("/token")) != 0 {
			t.Fatal("the loopback page exchanged the code or showed the identity in the browser")
		}
		if binding, err := fixture.completeWith(t, started, redirect.Query(), IdentityConfirmAccept); err != nil || binding.State != store.IdentityBindingBound {
			t.Fatalf("terminal completion after the loopback page: %+v %v", binding, err)
		}
	})
	t.Run("prompt then confirm binds and activates", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, distinctIdentity("confirm"), unboundSpec)
		started := fixture.start(t, false)
		binding, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmPrompt)
		if err != nil {
			t.Fatal(err)
		}
		want := store.ConnectionIdentity{AccountID: returnedMember + "-confirm", WorkspaceID: returnedWorkspace + "-confirm", WorkspaceName: "Operations HQ"}
		if binding == nil || binding.State != store.IdentityBindingPending || binding.ConnectionIdentity != want {
			t.Fatalf("held identity: %+v", binding)
		}
		assertNothingStored(t, state, fixture)
		bound, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, true)
		if err != nil || bound.State != store.IdentityBindingBound || bound.ConnectionIdentity != want {
			t.Fatalf("confirm: %+v %v", bound, err)
		}
		connection := fixture.inspect(t)
		if connection.AccountID != want.AccountID || connection.WorkspaceID != want.WorkspaceID || connection.WorkspaceLabel != "Operations HQ" || connection.AccountEpoch != fixture.connection.AccountEpoch {
			t.Fatalf("bound connection: %+v", connection)
		}
		if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateReady {
			t.Fatalf("credential after confirmation: %s", got)
		}
		if _, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, true); err == nil {
			t.Fatal("a settled identity was confirmed twice")
		}
	})
	t.Run("an operator label survives binding", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, returnedIdentity, func(spec *store.ConnectionSpec) { unboundSpec(spec); spec.WorkspaceLabel = "Ops" })
		started := fixture.start(t, false)
		if _, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmAccept); err != nil {
			t.Fatal(err)
		}
		if got := fixture.inspect(t).WorkspaceLabel; got != "Ops" {
			t.Fatalf("workspace label after binding: %q", got)
		}
	})
	t.Run("decline discards the credential and stores nothing", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, distinctIdentity("decline"), unboundSpec)
		started := fixture.start(t, false)
		if _, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmPrompt); err != nil {
			t.Fatal(err)
		}
		declined, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, false)
		if err != nil || declined.State != store.IdentityBindingDeclined {
			t.Fatalf("decline: %+v %v", declined, err)
		}
		assertNothingStored(t, state, fixture)
		if _, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, true); err == nil {
			t.Fatal("a declined identity could still be accepted")
		}
		assertNothingStored(t, state, fixture)
		// The connection can be authorized again from scratch.
		again := fixture.start(t, false)
		if binding, err := fixture.completeWith(t, again, fixture.authorize(t, again), IdentityConfirmAccept); err != nil || binding.State != store.IdentityBindingBound {
			t.Fatalf("authorization after a decline: %+v %v", binding, err)
		}
	})
	t.Run("a held identity expires, and a new start drops it", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, distinctIdentity("expire"), unboundSpec)
		started := fixture.start(t, false)
		if _, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmPrompt); err != nil {
			t.Fatal(err)
		}
		state.clock.Add(identityConfirmationWindow)
		if _, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, true); err == nil || !strings.Contains(err.Error(), "run oauth start again") {
			t.Fatalf("expired confirmation: %v", err)
		}
		assertNothingStored(t, state, fixture)
		second := fixture.start(t, false)
		if _, err := fixture.completeWith(t, second, fixture.authorize(t, second), IdentityConfirmPrompt); err != nil {
			t.Fatal(err)
		}
		fixture.start(t, false)
		if _, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, second.AttemptID, true); err == nil {
			t.Fatal("a restarted authorization left the earlier identity confirmable")
		}
		assertNothingStored(t, state, fixture)
	})
	t.Run("a confirmation names its own connection", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, returnedIdentity, unboundSpec)
		started := fixture.start(t, false)
		if _, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmPrompt); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.manager.ConfirmIdentity(t.Context(), "cn_other", started.AttemptID, true); err == nil {
			t.Fatal("another connection confirmed the held identity")
		}
		if _, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, true); err != nil {
			t.Fatalf("the right connection after a wrong one: %v", err)
		}
	})
	t.Run("a connection bound meanwhile is not rebound", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, returnedIdentity, unboundSpec)
		started := fixture.start(t, false)
		if _, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmPrompt); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.store.ReplaceConnectionAccount(t.Context(), fixture.connection.ConnectionID, store.ConnectionSpec{Provider: "notion", AccountID: "user-1", AccountLabel: "Operations", WorkspaceID: "ws-1", ServerURL: fixture.fake.ResourceURL(), SupportedActions: []string{"notion.read_page"}, EventCapabilities: []string{}}, 2000); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, true); err == nil {
			t.Fatal("a held identity bound a connection that was replaced meanwhile")
		}
		if connection := fixture.inspect(t); connection.AccountID != "user-1" {
			t.Fatalf("replaced connection after a stale confirmation: %+v", connection)
		}
	})
	t.Run("malformed returned identities are refused", func(t *testing.T) {
		for _, identity := range []map[string]any{
			{"user_id": returnedMember},
			{"user_id": "member\x1b[2J", "workspace_id": returnedWorkspace},
			{"user_id": returnedMember, "workspace_id": "work space"},
			{"user_id": strings.Repeat("m", 257), "workspace_id": returnedWorkspace},
		} {
			fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) { f.Identity = identity }, unboundSpec)
			started := fixture.start(t, false)
			if binding, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmPrompt); err == nil {
				t.Fatalf("identity %q was held: %+v", identity, binding)
			}
			if _, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, true); err == nil {
				t.Fatalf("identity %q could be confirmed", identity)
			}
		}
	})
	t.Run("a first sign-in must return both ids nonempty", func(t *testing.T) {
		// An id returned as an empty string or JSON null is not returned.
		// Each case uses ids no other subtest stores, for the byte scan.
		for _, mode := range []string{IdentityConfirmPrompt, IdentityConfirmAccept} {
			member, workspace := returnedMember+"-unreturned-"+mode, returnedWorkspace+"-unreturned-"+mode
			for _, identity := range []map[string]any{
				{"user_id": "", "workspace_id": workspace},
				{"user_id": member, "workspace_id": ""},
				{"user_id": nil, "workspace_id": workspace},
				{"user_id": member, "workspace_id": nil},
				{"user_id": nil, "workspace_id": nil},
			} {
				fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) { f.Identity = identity }, unboundSpec)
				started := fixture.start(t, false)
				binding, err := fixture.completeWith(t, started, fixture.authorize(t, started), mode)
				if err == nil || binding != nil || !strings.Contains(err.Error(), "carried no user and workspace identity") {
					t.Fatalf("%s completion returning %v: %+v %v", mode, identity, binding, err)
				}
				if _, err := fixture.manager.ConfirmIdentity(t.Context(), fixture.connection.ConnectionID, started.AttemptID, true); err == nil {
					t.Fatalf("identity %v could be confirmed", identity)
				}
				assertNothingStored(t, state, fixture)
			}
		}
	})
	t.Run("a returned workspace name loses control characters", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) {
			f.Identity = map[string]any{"user_id": returnedMember, "workspace_id": returnedWorkspace, "workspace_name": "Ops\x1b[31m\u202eHQ\n"}
		}, unboundSpec)
		started := fixture.start(t, false)
		binding, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmPrompt)
		if err != nil || binding.WorkspaceName != "Ops[31mHQ" {
			t.Fatalf("cleaned workspace name: %+v %v", binding, err)
		}
	})
}

func TestHostedMCPBoundConnectionKeepsStrictIdentity(t *testing.T) {
	state := newHostedState(t)
	t.Run("a later sign-in as another member is refused after binding", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, returnedIdentity, unboundSpec)
		started := fixture.start(t, false)
		if _, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmAccept); err != nil {
			t.Fatal(err)
		}
		live := fixture.credential(t)
		fixture.fake.Identity = map[string]any{"user_id": "member-other", "workspace_id": returnedWorkspace}
		again := fixture.start(t, false)
		// A bound connection ignores the confirmation mode: the match is exact.
		if _, err := fixture.completeWith(t, again, fixture.authorize(t, again), IdentityConfirmAccept); err == nil || !strings.Contains(err.Error(), "browser account does not match") {
			t.Fatalf("other member after binding: %v", err)
		}
		if connection := fixture.inspect(t); connection.AccountID != returnedMember || connection.WorkspaceID != returnedWorkspace {
			t.Fatalf("binding changed by a mismatched sign-in: %+v", connection)
		}
		if fixture.credential(t) != live {
			t.Fatal("a mismatched sign-in replaced the bound credential")
		}
	})
	t.Run("a refresh naming another workspace after binding requires reauthorization", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, returnedIdentity, unboundSpec)
		started := fixture.start(t, false)
		if _, err := fixture.completeWith(t, started, fixture.authorize(t, started), IdentityConfirmAccept); err != nil {
			t.Fatal(err)
		}
		fixture.fake.RefreshIdentity = map[string]any{"user_id": returnedMember, "workspace_id": "workspace-other"}
		state.clock.Add(2 * time.Hour)
		if got, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); got != StateReauthRequired || err == nil {
			t.Fatalf("refresh for another workspace after binding: %s %v", got, err)
		}
		if connection := fixture.inspect(t); connection.WorkspaceID != returnedWorkspace {
			t.Fatalf("binding changed by a refresh: %+v", connection)
		}
	})
}

func TestUnboundConnectionsAreOnlyForHostedMCP(t *testing.T) {
	state := newHostedState(t)
	for _, provider := range []string{"google", "github"} {
		spec := store.ConnectionSpec{Provider: provider, AccountLabel: "Operations", ServerURL: "https://api.example.test", SupportedActions: store.ValidActions(provider)[:1], EventCapabilities: []string{}}
		if _, err := state.store.RegisterConnection(t.Context(), spec, 1000); err == nil {
			t.Fatalf("%s connection without an account id was registered", provider)
		}
	}
	if err := state.store.ActivateConnectionForEpoch(t.Context(), "cn_missing", "ae_missing", "test", 1000); err == nil {
		t.Fatal("activation of a missing connection succeeded")
	}
	fixture := newHostedFixtureIn(t, state, returnedIdentity, unboundSpec)
	if err := state.store.ActivateConnectionForEpoch(t.Context(), fixture.connection.ConnectionID, fixture.connection.AccountEpoch, "test", 2000); err == nil || !strings.Contains(err.Error(), "names no confirmed account") {
		t.Fatalf("activation of an unbound connection without binding: %v", err)
	}
}
