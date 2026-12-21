package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// A credential refreshes only with the client and at the token endpoint it
// was issued under. These regressions come from the independent token-handling
// review (R1 and R2 there), with their assertions inverted.

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestAbandonedReRegistrationKeepsTheLiveCredentialRefreshing(t *testing.T) {
	fixture := newHostedFixture(t, nil, nil)
	fixture.connect(t)
	live := fixture.credential(t)
	before, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	abandoned := fixture.start(t, true) // the operator never finishes the browser step
	if abandoned.ClientRegistration != ClientRegistered || fixture.fake.Registrations() != 2 {
		t.Fatalf("explicit re-registration: %q with %d registrations", abandoned.ClientRegistration, fixture.fake.Registrations())
	}
	fixture.clock.Add(2 * time.Hour)
	state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err != nil || state != StateReady {
		t.Fatalf("live credential after an abandoned re-registration: %s %v", state, err)
	}
	refreshes := fixture.fakeRequests("/token")
	last := refreshes[len(refreshes)-1]
	if last.Form.Get("grant_type") != "refresh_token" || last.Form.Get("refresh_token") != live.RefreshToken || last.Form.Get("client_id") != before.ClientID {
		t.Fatalf("refresh used client %s, want the live client %s", last.Form.Get("client_id"), before.ClientID)
	}
	connection, err := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if err != nil || connection.Status != store.ConnectionActive {
		t.Fatalf("connection after an abandoned re-registration: %+v %v", connection, err)
	}
	if fixture.fake.GrantRevoked() {
		t.Fatal("the live grant was revoked")
	}
}

func TestReRegistrationAtANewIssuerNeverSendsTheOldRefreshTokenThere(t *testing.T) {
	fixture := newHostedFixture(t, func(f *mcpauthtest.Fake) { f.ExpiresIn = 60 }, nil)
	fixture.connect(t)
	live := fixture.credential(t)
	other := mcpauthtest.New(t, mcpauthtest.Options{TLS: true, ResourceURL: fixture.fake.ResourceURL()})
	other.ExpiresIn = 60
	fixture.fake.MutateProtectedResource = func(document map[string]any) {
		document["authorization_servers"] = []any{other.Issuer()}
	}
	// Without --register-client the changed issuer is refused.
	if _, err := fixture.manager.StartAuth(t.Context(), fixture.startInput(false)); err == nil || !strings.Contains(err.Error(), "authorization server changed") {
		t.Fatalf("changed issuer without --register-client: %v", err)
	}
	// Following that advice registers at the new issuer; the browser step is
	// not completed.
	pending, err := fixture.manager.StartAuth(t.Context(), fixture.startInput(true))
	if err != nil || other.Registrations() != 1 {
		t.Fatalf("--register-client at the new issuer: %v with %d registrations", err, other.Registrations())
	}
	config, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || config.Issuer != fixture.fake.Issuer() {
		t.Fatalf("live config after an uncompleted start at a new issuer: %+v %v", config, err)
	}
	fixture.clock.Add(3 * time.Minute)
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err != nil || state != StateReady {
		t.Fatalf("live refresh at the issuing server: %s %v", state, err)
	}
	refreshed := fixture.credential(t)
	for _, request := range other.Requests() {
		if request.Path == "/token" {
			t.Fatalf("the new issuer received a token request before any authorization with it completed: %+v", request.Form)
		}
	}
	issuingHost := hostOf(t, fixture.fake.Issuer())
	for _, record := range fixture.wire.all() {
		if strings.Contains(record.body, live.RefreshToken) && record.host != issuingHost {
			t.Fatalf("the refresh token issued by %s reached %s%s", issuingHost, record.host, record.path)
		}
	}

	// Completing the authorization at the new issuer switches the connection
	// to it, and only then; later refreshes go there with the new grant.
	redirect, err := other.Authorize(pending.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	if err = fixture.complete(t, pending, redirect.Query()); err != nil {
		t.Fatal(err)
	}
	config, err = fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || config.Issuer != other.Issuer() {
		t.Fatalf("config after completing at the new issuer: %+v %v", config, err)
	}
	fixture.clock.Add(3 * time.Minute)
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err != nil || state != StateReady {
		t.Fatalf("refresh after completing at the new issuer: %s %v", state, err)
	}
	for _, record := range fixture.wire.all() {
		if record.host != issuingHost && (strings.Contains(record.body, live.RefreshToken) || strings.Contains(record.body, refreshed.RefreshToken)) {
			t.Fatalf("a refresh token issued by %s reached %s%s", issuingHost, record.host, record.path)
		}
	}
}

func TestCompletionDuringRefreshKeepsTheCompletedCredential(t *testing.T) {
	fixture := newHostedFixture(t, func(f *mcpauthtest.Fake) { f.ExpiresIn = 60 }, nil)
	fixture.connect(t)
	next := fixture.start(t, true)
	redirect := fixture.authorize(t, next)
	base := fixture.manager.client.Transport
	var refreshing atomic.Bool
	var completeErr error
	fixture.manager.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/token" && refreshing.CompareAndSwap(true, false) {
			// The operator completes the new authorization while the refresh
			// of the old grant is on the wire.
			completeErr = fixture.complete(t, next, redirect)
		}
		return base.RoundTrip(request)
	})
	fixture.clock.Add(3 * time.Minute)
	refreshing.Store(true)
	state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	fixture.manager.client.Transport = base
	if completeErr != nil {
		t.Fatal(completeErr)
	}
	if err == nil || !strings.Contains(err.Error(), "new authorization completed") || state != StateReady {
		t.Fatalf("refresh racing a completion: %s %v", state, err)
	}
	attempt, err := fixture.store.InspectOAuthAttempt(t.Context(), next.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	config, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || config.ClientID != attempt.ClientID {
		t.Fatalf("config after a completion raced a refresh: %+v %v", config, err)
	}
	// The stored refresh token belongs to the completed client: the fake
	// refuses a refresh token presented with another client id.
	fixture.clock.Add(3 * time.Minute)
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err != nil || state != StateReady {
		t.Fatalf("refresh after the race: %s %v", state, err)
	}
}

// Operator-configured OAuth had the same shape: a start saved the new client
// id, endpoints, and client secret before completion, and refresh used them.
func TestAbandonedOperatorStartKeepsTheLiveClientAndSecret(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	live, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || !live.HasClientSecret {
		t.Fatalf("live operator config: %+v %v", live, err)
	}
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer other.Close()
	abandoned := fixture.config(t, "loopback")
	abandoned.ClientID = "other-client"
	abandoned.AuthEndpoint = other.URL + "/authorize"
	abandoned.TokenEndpoint = other.URL + "/token"
	if _, err = fixture.manager.StartAuth(t.Context(), FlowInput{Config: abandoned, ClientSecret: "other-client-secret", TTL: 5 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	after, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || after.ClientID != live.ClientID || after.TokenEndpoint != live.TokenEndpoint || after.UpdatedAt != live.UpdatedAt {
		t.Fatalf("an uncompleted start changed the live config: %+v %v", after, err)
	}
	secret, err := fixture.custody.Get(t.Context(), clientSecretKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch))
	if err != nil || secret.Credential.AccessToken != "client-secret-test" {
		t.Fatalf("an uncompleted start changed the live client secret: %v", err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	if err = fixture.custody.Put(t.Context(), key, Credential{AccessToken: "expired", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err != nil || state != StateReady {
		t.Fatalf("live refresh after an abandoned operator start: %s %v", state, err)
	}
	if elsewhere.Load() != 0 {
		t.Fatalf("the abandoned start's token endpoint received %d requests", elsewhere.Load())
	}
}

// Review R9, inverted: pausing a connection while its refresh is in flight
// keeps the rotated refresh token, so after resume the grant still refreshes
// instead of replaying a spent token that the server answers by revoking it.
func TestPauseDuringRefreshKeepsTheRotatedRefreshToken(t *testing.T) {
	fixture := newHostedFixture(t, nil, nil)
	fixture.connect(t)
	base := fixture.manager.client.Transport
	fixture.manager.client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/token" {
			unlock := fixture.store.LockConnection(fixture.connection.ConnectionID)
			_, _ = fixture.store.PauseConnection(t.Context(), fixture.connection.ConnectionID, fixture.clock.Now().UnixMilli())
			unlock()
		}
		return base.RoundTrip(request)
	})
	fixture.clock.Add(2 * time.Hour)
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err != nil || state != StateReady {
		t.Fatalf("refresh during pause: %s %v", state, err)
	}
	fixture.manager.client.Transport = base
	if connection := fixture.inspectConnection(t); connection.Status != store.ConnectionPaused {
		t.Fatalf("a refresh during pause reactivated the connection: %+v", connection)
	}
	rotated := fixture.credential(t)
	refreshes := fixture.fakeRequests("/token")
	if rotated.RefreshToken == refreshes[len(refreshes)-1].Form.Get("refresh_token") {
		t.Fatal("the rotated refresh token was not stored")
	}
	unlock := fixture.store.LockConnection(fixture.connection.ConnectionID)
	_, err := fixture.store.ResumeConnection(t.Context(), fixture.connection.ConnectionID, fixture.clock.Now().UnixMilli())
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	fixture.clock.Add(2 * time.Hour)
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err != nil || state != StateReady {
		t.Fatalf("refresh after resume: %s %v", state, err)
	}
	if fixture.fake.GrantRevoked() {
		t.Fatal("the grant was revoked after resume")
	}
	if connection := fixture.inspectConnection(t); connection.Status != store.ConnectionActive {
		t.Fatalf("connection after resume and refresh: %+v", connection)
	}
}

func (f hostedFixture) inspectConnection(t *testing.T) store.Connection {
	t.Helper()
	connection, err := f.store.InspectConnection(t.Context(), f.connection.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	return connection
}

// A consumed attempt is never completed again, so its operator-supplied
// client secret leaves custody whether or not the completion succeeds, and a
// failed completion keeps the live client secret.
func TestFailedOperatorCompletionDiscardsTheAttemptClientSecret(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.custody.Get(t.Context(), attemptClientSecretKey(started.AttemptID)); err == nil {
		t.Fatal("a completed attempt kept its client secret")
	}
	retry, err := fixture.manager.StartAuth(t.Context(), FlowInput{Config: fixture.config(t, "loopback"), ClientSecret: "retry-client-secret", TTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.custody.Get(t.Context(), attemptClientSecretKey(retry.AttemptID)); err != nil {
		t.Fatalf("pending attempt client secret: %v", err)
	}
	parsed, err := url.Parse(retry.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: retry.AttemptID, State: parsed.Query().Get("state"), Code: "refused-code"}); err == nil {
		t.Fatal("the provider's refusal did not fail the completion")
	}
	if _, err = fixture.custody.Get(t.Context(), attemptClientSecretKey(retry.AttemptID)); err == nil {
		t.Fatal("a failed completion left its attempt client secret in custody")
	}
	live, err := fixture.custody.Get(t.Context(), clientSecretKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch))
	if err != nil || live.Credential.AccessToken != "client-secret-test" {
		t.Fatalf("a failed completion changed the live client secret: %v", err)
	}
}
