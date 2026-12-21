package auth

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests pin how a refresh, a completion, and the host's start settle a
// connection's credential. Several are the token review's demonstrations with
// their expectations inverted.

func syntheticTokenFailure(request *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: request}
}

func (f oauthFixture) connect(t *testing.T) {
	t.Helper()
	started, state := start(t, f, "loopback", "")
	if _, err := f.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: f.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
}

func (f oauthFixture) inspect(t *testing.T) store.Connection {
	t.Helper()
	connection, err := f.store.InspectConnection(t.Context(), f.connection.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	return connection
}

type simulatedCrash struct{}

// crashAfterPut stops the process, by panicking, right after one custody
// write succeeds, leaving durable state as a crash would.
type crashAfterPut struct {
	Custody
	key   string
	armed atomic.Bool
}

func (c *crashAfterPut) Put(ctx context.Context, key string, credential Credential) error {
	err := c.Custody.Put(ctx, key, credential)
	if err == nil && key == c.key && c.armed.CompareAndSwap(true, false) {
		panic(simulatedCrash{})
	}
	return err
}

func completeUntilCrash(t *testing.T, manager *Manager, input CallbackInput) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			if _, ok := recovered.(simulatedCrash); !ok {
				panic(recovered)
			}
		}
	}()
	_, _ = manager.CompleteAuth(t.Context(), input)
	t.Fatal("the simulated crash did not happen")
}

// A refresh that fails while the operator pauses its connection leaves the
// connection paused, and the renewal loop does not revive it.
func TestFailedRefreshDuringPauseKeepsTheConnectionPaused(t *testing.T) {
	state := newHostedState(t)
	t.Run("hosted MCP, the token endpoint fails", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, nil, nil)
		fixture.connect(t)
		base := fixture.manager.client.Transport
		fixture.manager.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
			if request.URL.Path == "/token" {
				unlock := fixture.store.LockConnection(fixture.connection.ConnectionID)
				_, _ = fixture.store.PauseConnection(context.Background(), fixture.connection.ConnectionID, fixture.clock.Now().UnixMilli())
				unlock()
				return syntheticTokenFailure(request, http.StatusServiceUnavailable, `{}`), nil
			}
			return base.RoundTrip(request)
		})
		fixture.clock.Add(2 * time.Hour)
		state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
		fixture.manager.client.Transport = base
		if state != StateExpired || err == nil {
			t.Fatalf("refresh failing during pause: %s %v", state, err)
		}
		if connection := fixture.inspectConnection(t); connection.Status != store.ConnectionPaused {
			t.Fatalf("after the failed refresh: %s (%s)", connection.Status, connection.HealthReason)
		}
		if err = fixture.manager.RenewExpired(t.Context()); err != nil {
			t.Fatal(err)
		}
		if connection := fixture.inspectConnection(t); connection.Status != store.ConnectionPaused {
			t.Fatalf("after the next renewal tick: %s (%s)", connection.Status, connection.HealthReason)
		}
	})
	t.Run("operator OAuth, the grant is revoked", func(t *testing.T) {
		fixture := newOAuthFixtureIn(t, state, "google")
		fixture.connect(t)
		fixture.tokenHook.Store(func() {
			unlock := fixture.store.LockConnection(fixture.connection.ConnectionID)
			_, _ = fixture.store.PauseConnection(context.Background(), fixture.connection.ConnectionID, fixture.clock.Now().UnixMilli())
			unlock()
		})
		fixture.invalid.Store(true)
		fixture.clock.Add(2 * time.Hour)
		state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
		fixture.tokenHook.Store(func() {})
		if state != StateReauthRequired || err == nil {
			t.Fatalf("revoked refresh during pause: %s %v", state, err)
		}
		// The grant is dead, so the credential says so; the pause stands.
		if credentialState := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); credentialState != StateReauthRequired {
			t.Fatalf("credential after the revoked refresh: %s", credentialState)
		}
		if connection := fixture.inspect(t); connection.Status != store.ConnectionPaused {
			t.Fatalf("after the revoked refresh: %s (%s)", connection.Status, connection.HealthReason)
		}
		if err = fixture.manager.RenewExpired(t.Context()); err != nil {
			t.Fatal(err)
		}
		if connection := fixture.inspect(t); connection.Status != store.ConnectionPaused {
			t.Fatalf("after the next renewal tick: %s", connection.Status)
		}
	})
}

// An authorization that completes while a refresh of the grant it replaces is
// on the wire stays in force when that refresh fails.
func TestFailedRefreshDuringCompletionKeepsTheCompletedAuthorization(t *testing.T) {
	state := newHostedState(t)
	for _, failure := range []struct {
		name   string
		status int
		body   string
	}{
		{"the old grant is revoked", http.StatusBadRequest, `{"error":"invalid_grant"}`},
		{"the token endpoint fails", http.StatusServiceUnavailable, `{}`},
	} {
		t.Run(failure.name, func(t *testing.T) {
			fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) { f.ExpiresIn = 60 }, nil)
			fixture.connect(t)
			next := fixture.start(t, true)
			redirect := fixture.authorize(t, next)
			base := fixture.manager.client.Transport
			var refreshing atomic.Bool
			var completeErr error
			fixture.manager.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.URL.Path == "/token" && refreshing.CompareAndSwap(true, false) {
					completeErr = fixture.complete(t, next, redirect)
					return syntheticTokenFailure(request, failure.status, failure.body), nil
				}
				return base.RoundTrip(request)
			})
			fixture.clock.Add(3 * time.Minute)
			refreshing.Store(true)
			refreshState, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
			fixture.manager.client.Transport = base
			if completeErr != nil {
				t.Fatalf("completion: %v", completeErr)
			}
			if refreshState != StateReady || err == nil || !strings.Contains(err.Error(), "new authorization completed") {
				t.Fatalf("refresh overtaken by a completion: %s %v", refreshState, err)
			}
			connection := fixture.inspectConnection(t)
			config, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
			if err != nil {
				t.Fatal(err)
			}
			attempt, err := fixture.store.InspectOAuthAttempt(t.Context(), next.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			if connection.Status != store.ConnectionActive || connection.HealthReason != "oauth credential available" || fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID) != StateReady || config.ClientID != attempt.ClientID {
				t.Fatalf("the completed authorization was overwritten: connection %s (%s), credential %s", connection.Status, connection.HealthReason, fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID))
			}
		})
	}
}

// A crash after the new credential reaches custody but before its config is
// promoted leaves a credential bound to another client than the config. The
// next refresh asks for authorization again and sends its refresh token
// nowhere.
func TestCrashBeforeConfigPromotionSendsNoRefreshTokenAcrossClients(t *testing.T) {
	state := newHostedState(t)
	t.Run("hosted MCP at a new authorization server", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) { f.ExpiresIn = 60 }, nil)
		fixture.connect(t)
		other := mcpauthtest.New(t, mcpauthtest.Options{TLS: true, ResourceURL: fixture.fake.ResourceURL()})
		other.ExpiresIn = 60
		fixture.fake.MutateProtectedResource = func(d map[string]any) { d["authorization_servers"] = []any{other.Issuer()} }
		pending := fixture.start(t, true)
		redirect, err := other.Authorize(pending.AuthorizationURL)
		if err != nil {
			t.Fatal(err)
		}
		crashing := &crashAfterPut{Custody: fixture.custody, key: CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)}
		crashing.armed.Store(true)
		beforeCrash := NewManager(fixture.store, crashing, fixture.client, fixture.clock.Now)
		completeUntilCrash(t, beforeCrash, CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: pending.AttemptID, State: redirect.Query().Get("state"), Code: redirect.Query().Get("code"), Issuer: redirect.Query().Get("iss")})
		issuedByNew := fixture.credential(t)
		if config, _ := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID); config.Issuer != fixture.fake.Issuer() || issuedByNew.IssuedUnder.Issuer != other.Issuer() {
			t.Fatalf("the crash did not leave the new credential beside the old config: config %s, credential %s", config.Issuer, issuedByNew.IssuedUnder.Issuer)
		}
		oldTokenRequests, newTokenRequests := len(fixture.fakeRequests("/token")), 0
		restarted := NewManager(fixture.store, fixture.custody, fixture.client, fixture.clock.Now)
		t.Cleanup(func() { _ = restarted.Close() })
		fixture.clock.Add(2 * time.Minute)
		state, err := restarted.Refresh(t.Context(), fixture.connection.ConnectionID)
		if state != StateReauthRequired || err == nil || !strings.Contains(err.Error(), "oauth start") {
			t.Fatalf("refresh after the crash: %s %v", state, err)
		}
		for _, request := range other.Requests() {
			if request.Path == "/token" && request.Form.Get("grant_type") == "refresh_token" {
				newTokenRequests++
			}
		}
		if len(fixture.fakeRequests("/token")) != oldTokenRequests || newTokenRequests != 0 {
			t.Fatalf("a refresh token left after the crash: %d requests to the old issuer, %d to the new", len(fixture.fakeRequests("/token"))-oldTokenRequests, newTokenRequests)
		}
		if connection := fixture.inspectConnection(t); connection.Status != store.ConnectionReauthRequired || !strings.Contains(connection.HealthReason, "oauth start") {
			t.Fatalf("connection after the refused refresh: %s (%s)", connection.Status, connection.HealthReason)
		}
	})
	t.Run("operator OAuth with a new client", func(t *testing.T) {
		fixture := newOAuthFixtureIn(t, state, "google")
		fixture.connect(t)
		config := fixture.config(t, "loopback")
		config.ClientID = "client-id-replacement"
		started, err := fixture.manager.StartAuth(t.Context(), FlowInput{Config: config, ClientSecret: "client-secret-replacement", TTL: 5 * time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		crashing := &crashAfterPut{Custody: fixture.custody, key: CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)}
		crashing.armed.Store(true)
		beforeCrash := NewManager(fixture.store, crashing, fixture.server.Client(), fixture.clock.Now)
		completeUntilCrash(t, beforeCrash, CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: authorizationState(t, started), Code: "authorization-code-secret"})
		calls := fixture.tokenCalls.Load()
		restarted := NewManager(fixture.store, fixture.custody, fixture.server.Client(), fixture.clock.Now)
		t.Cleanup(func() { _ = restarted.Close() })
		fixture.clock.Add(2 * time.Hour)
		state, err := restarted.Refresh(t.Context(), fixture.connection.ConnectionID)
		if state != StateReauthRequired || err == nil || !strings.Contains(err.Error(), "oauth start") {
			t.Fatalf("refresh after the crash: %s %v", state, err)
		}
		if fixture.tokenCalls.Load() != calls {
			t.Fatal("the new client's refresh token went to the token endpoint with the old client")
		}
	})
}

func authorizationState(t *testing.T, started StartResult) string {
	t.Helper()
	parsed, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query().Get("state")
}

// A credential an earlier release stored carries no binding. An
// operator-configured one is refreshed under the current config, as that
// release did, and stamped with it; a hosted MCP one is never refreshed.
func TestCredentialsWithoutABindingAtUpgrade(t *testing.T) {
	state := newHostedState(t)
	t.Run("operator OAuth is refreshed and stamped", func(t *testing.T) {
		fixture := newOAuthFixtureIn(t, state, "google")
		fixture.connect(t)
		key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
		legacy := Credential{AccessToken: "legacy-access", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}
		if err := fixture.custody.Put(t.Context(), key, legacy); err != nil {
			t.Fatal(err)
		}
		if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); state != StateReady || err != nil {
			t.Fatalf("refresh of an unbound operator credential: %s %v", state, err)
		}
		record, err := fixture.custody.Get(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if want := (IssuedUnder{ClientID: "client-id", TokenEndpoint: fixture.server.URL + "/token"}); record.Credential.IssuedUnder != want || record.Credential.AccessToken != "access-token-two" {
			t.Fatalf("refreshed legacy credential: %+v", record.Credential.IssuedUnder)
		}
	})
	t.Run("hosted MCP asks for authorization again", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, nil, nil)
		fixture.connect(t)
		credential := fixture.credential(t)
		credential.IssuedUnder = IssuedUnder{}
		if err := fixture.custody.Put(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch), credential); err != nil {
			t.Fatal(err)
		}
		requests := len(fixture.fakeRequests("/token"))
		fixture.clock.Add(2 * time.Hour)
		if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); state != StateReauthRequired || err == nil {
			t.Fatalf("refresh of an unbound hosted credential: %s %v", state, err)
		}
		if len(fixture.fakeRequests("/token")) != requests {
			t.Fatal("an unbound hosted credential's refresh token was sent")
		}
	})
}

// A completion that arrives after its attempt expired, before the sweep,
// discards the attempt's verifier and operator client secret itself.
func TestLateCompletionDiscardsTheExpiredAttemptsArtifacts(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	fixture.clock.Add(6 * time.Minute)
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err == nil {
		t.Fatal("an expired attempt completed")
	}
	if err := fixture.manager.SweepExpiredAttempts(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, secretErr := fixture.custody.Get(t.Context(), attemptClientSecretKey(started.AttemptID))
	_, verifierErr := fixture.custody.Get(t.Context(), verifierKey(started.AttemptID))
	if secretErr == nil || verifierErr == nil {
		t.Fatalf("after a late completion and a sweep: attempt secret present=%v, verifier present=%v", secretErr == nil, verifierErr == nil)
	}
	if fixture.tokenCalls.Load() != 0 {
		t.Fatal("an expired attempt reached the token endpoint")
	}
}

// When the host starts, a hosted MCP credential authorized before discovery
// (a config without an issuer, as schema v12 wrote it) is retired without any
// request, even one that never expires, and its connection says to run oauth
// start. A paused connection stays paused, and its credential is retired too.
func TestHostStartRetiresPreDiscoveryHostedCredentials(t *testing.T) {
	state := newHostedState(t)
	db, err := sql.Open("sqlite", filepath.Join(state.root, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	legacy := func(t *testing.T) hostedFixture {
		fixture := newHostedFixtureIn(t, state, nil, nil)
		fixture.connect(t)
		if _, err := db.Exec(`UPDATE oauth_configs SET issuer='',resource='' WHERE connection_id=?`, fixture.connection.ConnectionID); err != nil {
			t.Fatal(err)
		}
		if err := fixture.custody.Put(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch), Credential{AccessToken: "v12-notion-access", RefreshToken: "v12-notion-refresh", TokenType: "Bearer"}); err != nil {
			t.Fatal(err)
		}
		return fixture
	}
	active := legacy(t)
	paused := legacy(t)
	if _, err = state.store.PauseConnection(t.Context(), paused.connection.ConnectionID, state.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	current := newHostedFixtureIn(t, state, nil, nil)
	current.connect(t)
	retiredRequests := len(active.fake.Requests()) + len(paused.fake.Requests())

	started := NewManager(state.store, state.custody, current.client, state.clock.Now)
	t.Cleanup(func() { _ = started.Close() })
	if err = started.RetirePreDiscoveryCredentials(t.Context()); err != nil {
		t.Fatal(err)
	}
	if connection := active.inspectConnection(t); connection.Status != store.ConnectionReauthRequired || connection.HealthReason != preDiscoveryMCPReason {
		t.Fatalf("pre-discovery connection at host start: %s (%s)", connection.Status, connection.HealthReason)
	}
	if connection := paused.inspectConnection(t); connection.Status != store.ConnectionPaused {
		t.Fatalf("paused pre-discovery connection at host start: %s", connection.Status)
	}
	for _, fixture := range []hostedFixture{active, paused} {
		if credentialState := started.CredentialState(t.Context(), fixture.connection.ConnectionID); credentialState != StateReauthRequired {
			t.Fatalf("pre-discovery credential at host start: %s", credentialState)
		}
	}
	if connection := current.inspectConnection(t); connection.Status != store.ConnectionActive || started.CredentialState(t.Context(), current.connection.ConnectionID) != StateReady {
		t.Fatalf("a discovered hosted connection was retired: %s", connection.Status)
	}
	state.clock.Add(30 * 24 * time.Hour)
	if err = started.RenewExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	if connection := active.inspectConnection(t); connection.Status != store.ConnectionReauthRequired {
		t.Fatalf("pre-discovery connection after renewal: %s", connection.Status)
	}
	if len(active.fake.Requests())+len(paused.fake.Requests()) != retiredRequests {
		t.Fatal("retiring a pre-discovery credential, or renewing after it, sent a request")
	}
}

// A refresh response's identity members are optional, because the provider's
// refresh response is not documented to carry them. A member present must
// match the bound one, and any mismatch stores nothing and asks for
// authorization again. The rule is the same whether the operator supplied the
// identity up front or confirmed it at the first sign-in.
func TestHostedMCPRefreshIdentityRule(t *testing.T) {
	state := newHostedState(t)
	paths := []struct {
		name              string
		spec              func(*store.ConnectionSpec)
		identity          func(*mcpauthtest.Fake)
		confirm           string
		member, workspace string
	}{
		{"supplied up front", nil, nil, "", "user-1", "ws-1"},
		{"confirmed at first sign-in", unboundSpec, returnedIdentity, IdentityConfirmAccept, returnedMember, returnedWorkspace},
	}
	for _, path := range paths {
		for _, response := range []struct {
			name     string
			identity func(member, workspace string) map[string]any
			accepted bool
		}{
			{"carries neither member", func(_, _ string) map[string]any { return nil }, true},
			// An id returned as an empty string or JSON null is not returned.
			{"carries both empty", func(_, _ string) map[string]any { return map[string]any{"user_id": "", "workspace_id": ""} }, true},
			{"carries both null", func(_, _ string) map[string]any { return map[string]any{"user_id": nil, "workspace_id": nil} }, true},
			{"carries a null user and the matching workspace", func(_, workspace string) map[string]any {
				return map[string]any{"user_id": nil, "workspace_id": workspace}
			}, true},
			{"carries an empty user and another workspace", func(_, _ string) map[string]any {
				return map[string]any{"user_id": "", "workspace_id": "workspace-other"}
			}, false},
			{"carries only the matching user", func(member, _ string) map[string]any { return map[string]any{"user_id": member} }, true},
			{"carries only the matching workspace", func(_, workspace string) map[string]any { return map[string]any{"workspace_id": workspace} }, true},
			{"carries both, matching", func(member, workspace string) map[string]any {
				return map[string]any{"user_id": member, "workspace_id": workspace}
			}, true},
			{"carries only another user", func(_, _ string) map[string]any { return map[string]any{"user_id": "member-other"} }, false},
			{"carries only another workspace", func(_, _ string) map[string]any { return map[string]any{"workspace_id": "workspace-other"} }, false},
			{"carries the user and another workspace", func(member, _ string) map[string]any {
				return map[string]any{"user_id": member, "workspace_id": "workspace-other"}
			}, false},
		} {
			t.Run(path.name+"/"+response.name, func(t *testing.T) {
				fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) {
					if path.identity != nil {
						path.identity(f)
					}
					f.RefreshIdentity = response.identity(path.member, path.workspace)
				}, path.spec)
				started := fixture.start(t, false)
				if _, err := fixture.completeWith(t, started, fixture.authorize(t, started), path.confirm); err != nil {
					t.Fatal(err)
				}
				if connection := fixture.inspect(t); connection.AccountID != path.member || connection.WorkspaceID != path.workspace {
					t.Fatalf("bound identity: %s %s", connection.AccountID, connection.WorkspaceID)
				}
				before := fixture.credential(t)
				fixture.clock.Add(2 * time.Hour)
				refreshState, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
				after := fixture.credential(t)
				connection := fixture.inspect(t)
				if response.accepted {
					if refreshState != StateReady || err != nil || after.AccessToken == before.AccessToken || connection.Status != store.ConnectionActive {
						t.Fatalf("accepted refresh: %s %v; stored new token=%v; connection %s", refreshState, err, after.AccessToken != before.AccessToken, connection.Status)
					}
					return
				}
				if refreshState != StateReauthRequired || err == nil || after.AccessToken != before.AccessToken || after.RefreshToken != before.RefreshToken {
					t.Fatalf("mismatched refresh: %s %v; stored new token=%v", refreshState, err, after.AccessToken != before.AccessToken)
				}
				if connection.Status != store.ConnectionReauthRequired || fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID) != StateReauthRequired {
					t.Fatalf("after a mismatched refresh: connection %s, credential %s", connection.Status, fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID))
				}
			})
		}
	}
}
