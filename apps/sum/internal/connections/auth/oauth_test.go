package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type mutableClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *mutableClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *mutableClock) Add(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

type oauthFixture struct {
	store      *store.Store
	storePath  string
	custody    *FileCustody
	manager    *Manager
	server     *httptest.Server
	connection store.Connection
	clock      *mutableClock
	verifier   *atomic.Value
	tokenCalls *atomic.Int64
	invalid    *atomic.Bool
	tokenHook  *atomic.Value
	identity   *atomic.Value
	// rotate makes the provider issue a new refresh token with every refresh
	// and refuse the one it replaced, as a provider that rotates does.
	rotate *atomic.Bool
}

func newOAuthFixture(t *testing.T, mode string) oauthFixture {
	return newOAuthFixtureProvider(t, "google")
}

func newOAuthFixtureProvider(t *testing.T, provider string) oauthFixture {
	t.Helper()
	return newOAuthFixtureIn(t, newHostedState(t), provider)
}

// newOAuthFixtureIn gives an operator-configured OAuth connection its own
// provider server and manager in shared durable state, so a test with several
// cases migrates one database.
func newOAuthFixtureIn(t *testing.T, state hostedState, provider string) oauthFixture {
	t.Helper()
	verifier := &atomic.Value{}
	tokenCalls := atomic.Int64{}
	invalid := atomic.Bool{}
	tokenHook := &atomic.Value{}
	identity := &atomic.Value{}
	rotate := &atomic.Bool{}
	liveRefreshToken := &atomic.Value{}
	liveRefreshToken.Store("refresh-token-one")
	rotations := atomic.Int64{}
	identity.Store(`{"sub":"acct","id":"acct","user_id":"acct","login":"acct","workspace_id":"ws-1"}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/v3/userinfo" || r.URL.Path == "/v1/users/me" || r.URL.Path == "/user" {
			w.Header().Set("Content-Type", "application/json")
			body, _ := identity.Load().(string)
			_, _ = w.Write([]byte(body))
			return
		}
		if r.URL.Path != "/token" {
			http.NotFound(w, r)
			return
		}
		tokenCalls.Add(1)
		if hook, ok := tokenHook.Load().(func()); ok {
			hook()
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("token form: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "authorization-code-secret" || r.Form.Get("code_verifier") == "" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_request"}`))
				return
			}
			verifier.Store(r.Form.Get("code_verifier"))
			_, _ = w.Write([]byte(`{"access_token":"access-token-one","refresh_token":"refresh-token-one","token_type":"Bearer","expires_in":3600}`))
		case "refresh_token":
			if rotate.Load() {
				if invalid.Load() || r.Form.Get("refresh_token") != liveRefreshToken.Load() {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
					return
				}
				rotation := strconv.FormatInt(rotations.Add(1), 10)
				liveRefreshToken.Store("refresh-token-rotated-" + rotation)
				_, _ = w.Write([]byte(`{"access_token":"access-token-rotated-` + rotation + `","refresh_token":"refresh-token-rotated-` + rotation + `","token_type":"Bearer","expires_in":3600}`))
				return
			}
			if invalid.Load() || r.Form.Get("refresh_token") == "revoked-refresh-token" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"revoked refresh-token-one"}`))
				return
			}
			if r.Form.Get("refresh_token") != "refresh-token-one" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_request"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"access-token-two","token_type":"Bearer","expires_in":3600}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unsupported_grant_type"}`))
		}
	}))
	t.Cleanup(server.Close)
	st, custody, clock := state.store, state.custody, state.clock
	actions := []string{"google.docs.read"}
	if provider == "github" {
		actions = []string{"github.repo.read"}
	}
	connection, err := st.RegisterConnection(t.Context(), store.ConnectionSpec{Provider: provider, AccountID: "acct", AccountLabel: "Account", ServerURL: server.URL, SupportedActions: actions, EventCapabilities: []string{}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager(st, custody, server.Client(), clock.Now)
	t.Cleanup(func() { _ = manager.Close() })
	return oauthFixture{store: st, storePath: filepath.Join(state.root, "state.sqlite"), custody: custody, manager: manager, server: server, connection: connection, clock: clock, verifier: verifier, tokenCalls: &tokenCalls, invalid: &invalid, tokenHook: tokenHook, identity: identity, rotate: rotate}
}

func loopbackRedirectURI(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://127.0.0.1:" + strconv.Itoa(port) + "/callback"
}

func (f oauthFixture) config(t *testing.T, mode string) store.OAuthConfig {
	redirectURI := f.server.URL + "/callback"
	if mode == "loopback" {
		redirectURI = loopbackRedirectURI(t)
	}
	return store.OAuthConfig{ConnectionID: f.connection.ConnectionID, AccountEpoch: f.connection.AccountEpoch, Provider: f.connection.Provider, ClientID: "client-id", AuthEndpoint: f.server.URL + "/authorize", TokenEndpoint: f.server.URL + "/token", RedirectURI: redirectURI, Scopes: []string{"docs.readonly"}, Mode: mode}
}

func start(t *testing.T, fixture oauthFixture, mode, relaySecret string) (StartResult, string) {
	t.Helper()
	started, err := fixture.manager.StartAuth(t.Context(), FlowInput{Config: fixture.config(t, mode), ClientSecret: "client-secret-test", RelaySecret: relaySecret, TTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("code_challenge") == "" || parsed.Query().Get("code_challenge_method") != "S256" || parsed.Query().Get("state") == "" {
		t.Fatalf("authorization URL missing PKCE/state: %s", started.AuthorizationURL)
	}
	return started, parsed.Query().Get("state")
}

func TestOAuthLoopbackPKCECallbackAndRefresh(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	authorizationURL, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	callbackURL, err := url.Parse(authorizationURL.Query().Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	callbackQuery := callbackURL.Query()
	callbackQuery.Set("state", state)
	callbackQuery.Set("code", "authorization-code-secret")
	callbackURL.RawQuery = callbackQuery.Encode()
	callbackResponse, err := fixture.server.Client().Get(callbackURL.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = callbackResponse.Body.Close()
	if callbackResponse.StatusCode != http.StatusOK {
		t.Fatalf("loopback callback status %d", callbackResponse.StatusCode)
	}
	if state := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); state != StateReady {
		t.Fatalf("credential state after callback: %s", state)
	}
	record, err := fixture.custody.Get(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch))
	if err != nil || record.Credential.AccessToken != "access-token-one" || record.Credential.RefreshToken != "refresh-token-one" {
		t.Fatalf("stored credential: %+v %v", record, err)
	}
	if fixture.verifier.Load() == nil {
		t.Fatal("token endpoint did not receive a PKCE verifier")
	}
	if err = fixture.custody.Put(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch), Credential{AccessToken: "access-token-one", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	credentialState, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err != nil || credentialState != StateReady {
		t.Fatalf("refresh: %s %v", credentialState, err)
	}
	record, err = fixture.custody.Get(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch))
	if err != nil || record.Credential.AccessToken != "access-token-two" || record.Credential.RefreshToken != "refresh-token-one" {
		t.Fatalf("refreshed credential: %+v %v", record, err)
	}
}

func TestOAuthOperatorConfiguredInstalledAppFlows(t *testing.T) {
	for _, provider := range []string{"google", "github"} {
		t.Run(provider, func(t *testing.T) {
			fixture := newOAuthFixtureProvider(t, provider)
			started, state := start(t, fixture, "loopback", "")
			if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
				t.Fatal(err)
			}
			if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateReady {
				t.Fatalf("%s credential state %s", provider, got)
			}
		})
	}
}

func TestOAuthTokenEndpointRedirectIsNotFollowed(t *testing.T) {
	targetCalls := atomic.Int64{}
	targetBody := atomic.Value{}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		targetBody.Store(string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"unexpected"}`))
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/token", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	manager := NewManager(nil, nil, redirector.Client(), nil)
	defer func() { _ = manager.Close() }()
	values := url.Values{}
	values.Set("code", "authorization-code-secret")
	values.Set("client_secret", "client-secret-test")
	_, _, err := manager.tokenRequest(t.Context(), redirector.URL+"/token", values)
	if err == nil {
		t.Fatal("redirected OAuth token request unexpectedly succeeded")
	}
	if targetCalls.Load() != 0 {
		body, _ := targetBody.Load().(string)
		t.Fatalf("OAuth token redirect was followed %d times with body %q", targetCalls.Load(), body)
	}
}

func TestOAuthRejectsWrongStateReplayExpiryAndAttempt(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	calls := fixture.tokenCalls.Load()
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: "wrong-state", Code: "authorization-code-secret"}); !errors.Is(err, store.ErrOAuthCallbackRejected) {
		t.Fatalf("wrong state: %v", err)
	}
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: "wrong-attempt", State: state, Code: "authorization-code-secret"}); !errors.Is(err, store.ErrOAuthCallbackRejected) {
		t.Fatalf("wrong attempt: %v", err)
	}
	fixture.clock.Add(6 * time.Minute)
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); !errors.Is(err, store.ErrOAuthCallbackRejected) {
		t.Fatalf("expired attempt: %v", err)
	}
	if fixture.tokenCalls.Load() != calls {
		t.Fatal("rejected callback reached token endpoint")
	}

	fixture = newOAuthFixture(t, "loopback")
	started, state = start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); !errors.Is(err, store.ErrOAuthCallbackRejected) {
		t.Fatalf("replay: %v", err)
	}
	if fixture.tokenCalls.Load() != 1 {
		t.Fatalf("replayed callback reached token endpoint %d times", fixture.tokenCalls.Load())
	}
}

func relaySignature(secret, attemptID, state, connectionID string, relayTime int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(attemptID + "\n" + state + "\n" + connectionID + "\nauthorization-code-secret\n" + strconv.FormatInt(relayTime, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestOAuthRelayCallbackRequiresSignedBoundedHandoff(t *testing.T) {
	fixture := newOAuthFixture(t, "relay")
	started, state := start(t, fixture, "relay", "relay-secret")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err == nil || !strings.Contains(err.Error(), "relay authentication") {
		t.Fatalf("unsigned relay callback: %v", err)
	}
	relayTime := fixture.clock.Now().UnixMilli()
	signature := relaySignature("relay-secret", started.AttemptID, state, fixture.connection.ConnectionID, relayTime)
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "tampered-code", RelayTime: relayTime, RelaySignature: signature}); err == nil || !strings.Contains(err.Error(), "relay authentication") {
		t.Fatalf("tampered relay code: %v", err)
	}
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret", RelayTime: relayTime, RelaySignature: signature}); err != nil {
		t.Fatal(err)
	}
	if state := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); state != StateReady {
		t.Fatalf("relay credential state: %s", state)
	}
	database, err := os.ReadFile(filepath.Join(filepath.Dir(fixture.custody.dir), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(database), "relay-secret") || strings.Contains(string(database), "client-secret-test") {
		t.Fatal("database persisted relay or client secret material")
	}
}

func TestOAuthCompletionDoesNotActivateReplacedConnectionIdentity(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	earlySpec := store.ConnectionSpec{Provider: fixture.connection.Provider, AccountID: "acct-before-callback", AccountLabel: "Replacement", ServerURL: fixture.server.URL, SupportedActions: fixture.connection.SupportedActions, EventCapabilities: fixture.connection.EventCapabilities}
	if _, err := fixture.store.ReplaceConnectionAccount(context.Background(), fixture.connection.ConnectionID, earlySpec, 1500); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err == nil {
		t.Fatalf("pre-replaced completion: %v", err)
	}
	if fixture.tokenCalls.Load() != 0 {
		t.Fatalf("pre-replaced callback reached token endpoint %d times", fixture.tokenCalls.Load())
	}

	fixture = newOAuthFixture(t, "loopback")
	started, state = start(t, fixture, "loopback", "")
	fixture.tokenHook.Store(func() {
		spec := store.ConnectionSpec{Provider: fixture.connection.Provider, AccountID: "acct-replaced", AccountLabel: "Replacement", ServerURL: fixture.server.URL, SupportedActions: fixture.connection.SupportedActions, EventCapabilities: fixture.connection.EventCapabilities}
		if _, err := fixture.store.ReplaceConnectionAccount(context.Background(), fixture.connection.ConnectionID, spec, 2000); err != nil {
			t.Errorf("replace connection during token exchange: %v", err)
		}
	})
	_, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"})
	if err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("replacement completion: %v", err)
	}
	connection, inspectErr := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if inspectErr != nil || connection.Status != store.ConnectionReauthRequired {
		t.Fatalf("replaced connection was activated by old credential: %+v %v", connection, inspectErr)
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
		t.Fatalf("new epoch unexpectedly has a credential: %s", got)
	}
	if got := fixture.custody.State(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)); got != StateUnavailable {
		t.Fatalf("orphaned prior epoch credential remains after activation rejection: %s", got)
	}

	fixture = newOAuthFixture(t, "loopback")
	started, state = start(t, fixture, "loopback", "")
	fixture.tokenHook.Store(func() {
		if _, err := fixture.store.RemoveConnection(context.Background(), fixture.connection.ConnectionID, 2000); err != nil {
			t.Errorf("remove connection during token exchange: %v", err)
		}
	})
	_, err = fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"})
	if err == nil || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("removed-during-completion callback: %v", err)
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
		t.Fatalf("removed connection unexpectedly has a credential: %s", got)
	}
}

func TestOAuthCompletionAfterConnectionRemovalReachesNoTokenEndpoint(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.store.RemoveConnection(context.Background(), fixture.connection.ConnectionID, 1500); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err == nil {
		t.Fatal("removed connection OAuth callback unexpectedly completed")
	}
	if fixture.tokenCalls.Load() != 0 {
		t.Fatalf("removed connection callback reached token endpoint %d times", fixture.tokenCalls.Load())
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
		t.Fatalf("removed connection credential state %s", got)
	}
}

func TestOAuthCustodyStatesAndInvalidGrant(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	if err := fixture.custody.Put(t.Context(), key, Credential{AccessToken: "access-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if got := fixture.custody.State(t.Context(), key); got != StateExpired {
		t.Fatalf("expired state %s", got)
	}
	if _, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err == nil {
		t.Fatal("expired credential without refresh token unexpectedly refreshed")
	}
	connection, err := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if err != nil || connection.Status != store.ConnectionExpired {
		t.Fatalf("expired connection state %+v %v", connection, err)
	}
	if err := fixture.custody.Put(t.Context(), key, Credential{AccessToken: "access-token-one", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	fixture.invalid.Store(true)
	state, err = fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err == nil || state != StateReauthRequired {
		t.Fatalf("invalid grant refresh state=%s err=%v", state, err)
	}
	if got := fixture.custody.State(t.Context(), key); got != StateReauthRequired {
		t.Fatalf("custody reauth state %s", got)
	}
	connection, err = fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if err != nil || connection.Status != store.ConnectionReauthRequired {
		t.Fatalf("connection reauth state %+v %v", connection, err)
	}
	if err = os.Remove(fixture.custody.keyPath()); err != nil {
		t.Fatal(err)
	}
	if got := fixture.custody.State(t.Context(), key); got != StateLocked {
		t.Fatalf("locked custody state %s", got)
	}
	if err = os.Remove(fixture.custody.recordPath(key)); err != nil {
		t.Fatal(err)
	}
	if got := fixture.custody.State(t.Context(), key); got != StateUnavailable {
		t.Fatalf("unavailable custody state %s", got)
	}
}

func TestOAuthRefreshDoesNotActivateReplacedConnectionIdentity(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	if err := fixture.custody.Put(t.Context(), key, Credential{AccessToken: "access-token-one", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	fixture.tokenHook.Store(func() {
		spec := store.ConnectionSpec{Provider: fixture.connection.Provider, AccountID: "acct-replaced", AccountLabel: "Replacement", ServerURL: fixture.server.URL, SupportedActions: fixture.connection.SupportedActions, EventCapabilities: fixture.connection.EventCapabilities}
		if _, err := fixture.store.ReplaceConnectionAccount(context.Background(), fixture.connection.ConnectionID, spec, 2000); err != nil {
			t.Errorf("replace connection during refresh: %v", err)
		}
	})
	refreshState, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err == nil || refreshState != StateReauthRequired || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("replacement refresh state=%s err=%v", refreshState, err)
	}
	connection, inspectErr := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if inspectErr != nil || connection.Status != store.ConnectionReauthRequired {
		t.Fatalf("replaced connection was activated by refreshed old credential: %+v %v", connection, inspectErr)
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
		t.Fatalf("new epoch unexpectedly has a refreshed credential: %s", got)
	}
}

func TestOAuthRefreshDoesNotWriteAfterConnectionRemoval(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	if err := fixture.custody.Put(t.Context(), key, Credential{AccessToken: "access-token-one", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	fixture.tokenHook.Store(func() {
		if _, err := fixture.store.RemoveConnection(context.Background(), fixture.connection.ConnectionID, 2000); err != nil {
			t.Errorf("remove connection during refresh: %v", err)
		}
	})
	refreshState, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err == nil || refreshState != StateUnavailable || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("removed refresh state=%s err=%v", refreshState, err)
	}
	record, getErr := fixture.custody.Get(t.Context(), key)
	if getErr != nil || record.Credential.AccessToken != "access-token-one" {
		t.Fatalf("removed connection credential was overwritten: %+v %v", record, getErr)
	}
}

func TestPauseDuringCompleteAuthPreservesExistingEpochCredential(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	if err := fixture.custody.Put(t.Context(), key, Credential{AccessToken: "prior-access-token", RefreshToken: "prior-refresh-token", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(time.Hour).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	started, state = start(t, fixture, "loopback", "")
	fixture.tokenHook.Store(func() {
		if _, err := fixture.store.PauseConnection(context.Background(), fixture.connection.ConnectionID, 2000); err != nil {
			t.Errorf("pause connection during completion: %v", err)
		}
	})
	_, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"})
	if err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("paused completion error: %v", err)
	}
	connection, inspectErr := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if inspectErr != nil || connection.Status != store.ConnectionPaused || connection.AccountEpoch != fixture.connection.AccountEpoch {
		t.Fatalf("paused completion changed connection lifecycle: %+v %v", connection, inspectErr)
	}
	record, getErr := fixture.custody.Get(t.Context(), key)
	if getErr != nil || record.Credential.AccessToken != "prior-access-token" || record.Credential.RefreshToken != "prior-refresh-token" {
		t.Fatalf("paused completion destroyed the live epoch credential: %+v %v", record, getErr)
	}
	if _, err = fixture.store.ResumeConnection(t.Context(), fixture.connection.ConnectionID, 3000); err != nil {
		t.Fatalf("resume after paused completion: %v", err)
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateReady {
		t.Fatalf("resumed connection credential state: %s", got)
	}
}

// A connection paused while its refresh is in flight keeps the refreshed
// credential: the provider already spent the previous refresh token, so
// dropping the response would strand the grant. Activation waits for resume.
func TestPauseDuringRefreshStoresTheRefreshedCredential(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	prior := Credential{AccessToken: "prior-access-token", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}
	if err := fixture.custody.Put(t.Context(), key, prior); err != nil {
		t.Fatal(err)
	}
	fixture.tokenHook.Store(func() {
		if _, err := fixture.store.PauseConnection(context.Background(), fixture.connection.ConnectionID, 2000); err != nil {
			t.Errorf("pause connection during refresh: %v", err)
		}
	})
	refreshState, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err != nil || refreshState != StateReady {
		t.Fatalf("paused refresh state=%s err=%v", refreshState, err)
	}
	connection, inspectErr := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if inspectErr != nil || connection.Status != store.ConnectionPaused || connection.AccountEpoch != fixture.connection.AccountEpoch {
		t.Fatalf("paused refresh changed connection lifecycle: %+v %v", connection, inspectErr)
	}
	record, getErr := fixture.custody.Get(t.Context(), key)
	if getErr != nil || record.Credential.AccessToken != "access-token-two" || record.Credential.RefreshToken != prior.RefreshToken {
		t.Fatalf("paused refresh did not store the refreshed credential: %+v %v", record, getErr)
	}
	if _, err = fixture.store.ResumeConnection(t.Context(), fixture.connection.ConnectionID, 3000); err != nil {
		t.Fatalf("resume after paused refresh: %v", err)
	}
	fixture.tokenHook.Store(func() {})
	refreshState, err = fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err != nil || refreshState != StateReady {
		t.Fatalf("resumed connection with the refreshed credential: %s %v", refreshState, err)
	}
}

func TestOAuthTransientActivationFailureRestoresPriorCredential(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	prior := Credential{AccessToken: "prior-access-token", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}
	if err := fixture.custody.Put(t.Context(), key, prior); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(filepath.Dir(fixture.custody.dir), "state.sqlite")
	blocker, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	blocker.SetMaxOpenConns(1)
	writeTx, err := blocker.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writeTx.ExecContext(t.Context(), `UPDATE connections SET updated_at=updated_at WHERE connection_id=?`, fixture.connection.ConnectionID); err != nil {
		writeTx.Rollback()
		t.Fatal(err)
	}
	refreshState, refreshErr := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if rollbackErr := writeTx.Rollback(); rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
	// The renewed credential was kept unverified before its identity check;
	// the failed activation puts custody back to that, never ready.
	if refreshErr == nil || refreshState != StateUnverified {
		t.Fatalf("transient activation failure state=%s err=%v", refreshState, refreshErr)
	}
	record, getErr := fixture.custody.Get(t.Context(), key)
	if getErr != nil || record.Credential.AccessToken != "access-token-two" || record.Credential.RefreshToken != prior.RefreshToken || record.State != StateUnverified {
		t.Fatalf("transient activation failure left custody %+v %v, want the renewed credential unverified", record, getErr)
	}
	tokens := fixture.tokenCalls.Load()
	refreshState, refreshErr = fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if refreshErr != nil || refreshState != StateReady || fixture.tokenCalls.Load() != tokens {
		t.Fatalf("activation did not recover after the transient failure: %s %v, %d token requests", refreshState, refreshErr, fixture.tokenCalls.Load()-tokens)
	}
}

func TestOAuthCompletionRejectsNestedIdentityDecoy(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	fixture.identity.Store(`{"sub":"different-account","email":"different@example.test","profile":{"id":"acct","email":"acct","user_id":"acct","login":"acct"}}`)
	started, state := start(t, fixture, "loopback", "")
	_, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"})
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("nested identity decoy completed: %v", err)
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
		t.Fatalf("nested identity decoy stored a credential: %s", got)
	}
}

func TestAccountIdentityValuesUseProviderCanonicalFields(t *testing.T) {
	google := map[string]any{"sub": "google-sub", "email": "google@example.test", "nested": map[string]any{"id": "decoy"}}
	if got := accountIdentityValues("google", google); !slices.Equal(got, []string{"google-sub", "google@example.test"}) {
		t.Fatalf("google canonical identities: %v", got)
	}
	github := map[string]any{"id": float64(42), "login": "octocat", "nested": map[string]any{"sub": "decoy"}}
	if got := accountIdentityValues("github", github); !slices.Equal(got, []string{"42", "octocat"}) {
		t.Fatalf("github canonical identities: %v", got)
	}
	// A hosted MCP connection's identity comes only from its token response;
	// no HTTP identity document or endpoint exists for it.
	notion := map[string]any{"id": "bot-user", "bot": map[string]any{"owner": map[string]any{"user": map[string]any{"id": "owner-user"}}}, "workspace_id": "workspace"}
	if got := accountIdentityValues("notion", notion); got != nil {
		t.Fatalf("hosted MCP identity was read from an HTTP document: %v", got)
	}
	if got := identityEndpointFor("notion", "https://mcp.example.test/mcp", "https://api.example.test/v1/users/me"); got != "" {
		t.Fatalf("hosted MCP connection has an HTTP identity endpoint: %q", got)
	}
}

func TestOAuthArtifactsDoNotLeakCodesOrTokens(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	_, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"})
	if err != nil {
		t.Fatal(err)
	}
	fixture.invalid.Store(true)
	if putErr := fixture.custody.Put(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch), Credential{AccessToken: "access-token-one", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); putErr != nil {
		t.Fatal(putErr)
	}
	_, refreshErr := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if refreshErr == nil {
		t.Fatal("expected invalid grant")
	}
	secrets := []string{"authorization-code-secret", "access-token-one", "access-token-two", "refresh-token-one", "client-secret-test", fixture.verifier.Load().(string)}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(refreshErr.Error(), secret) {
			t.Fatalf("refresh error leaked %q", secret)
		}
	}
	root := filepath.Dir(fixture.custody.dir)
	err = filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || info.IsDir() {
			return walkErr
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		for _, secret := range secrets {
			if secret != "" && strings.Contains(string(body), secret) {
				t.Errorf("custody artifact %s leaked a secret", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	database, err := os.ReadFile(filepath.Join(filepath.Dir(fixture.custody.dir), "state.sqlite"))
	if err == nil {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(string(database), secret) {
				t.Fatalf("database leaked a secret")
			}
		}
	}
	snapshot, err := fixture.store.Snapshot(t.Context(), "work")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(string(encoded), secret) {
			t.Fatalf("snapshot leaked a secret")
		}
	}
}

func TestFileCustodyEnforcesOwnerOnlyPermissions(t *testing.T) {
	root := t.TempDir()
	custody, err := OpenFileCustody(filepath.Join(root, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(t.Context(), "permission-test", Credential{AccessToken: "permission-secret"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{custody.dir, custody.keyPath(), custody.recordPath("permission-test")} {
		info, statErr := os.Lstat(path)
		if statErr != nil {
			t.Fatal(statErr)
		}
		want := os.FileMode(0600)
		if info.IsDir() {
			want = 0700
		}
		if info.Mode().Perm() != want {
			t.Fatalf("%s mode %o want %o", path, info.Mode().Perm(), want)
		}
	}
	if err = os.Chmod(custody.recordPath("permission-test"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = custody.Get(t.Context(), "permission-test"); err == nil {
		t.Fatal("group-readable custody record was accepted")
	}
	if err = os.Chmod(custody.dir, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = OpenFileCustody(custody.dir); err == nil {
		t.Fatal("group-readable custody directory was accepted")
	}
}

func TestOAuthRenewalSkipsRemovedConnection(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	if err := fixture.custody.Put(t.Context(), key, Credential{AccessToken: "access-token-one", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if err := fixture.manager.DiscardEpoch(t.Context(), fixture.connection.ConnectionID, fixture.connection.AccountEpoch); err != nil {
		t.Fatal(err)
	}
	if got := fixture.custody.State(t.Context(), key); got != StateUnavailable {
		t.Fatalf("discarded epoch credential state %s", got)
	}
	if err := fixture.custody.Put(t.Context(), key, Credential{AccessToken: "access-token-one", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.RemoveConnection(t.Context(), fixture.connection.ConnectionID, fixture.clock.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	calls := fixture.tokenCalls.Load()
	if _, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err == nil {
		t.Fatal("explicit refresh used a removed connection")
	}
	if err := fixture.manager.RenewExpired(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fixture.tokenCalls.Load() != calls {
		t.Fatal("renewal used a refresh token after connection removal")
	}
}

func TestOAuthCompletionRejectsMismatchedBrowserAccount(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.store.SetConnectionStatus(t.Context(), fixture.connection.ConnectionID, store.ConnectionReauthRequired, "test reauthentication", 1500); err != nil {
		t.Fatal(err)
	}
	fixture.identity.Store(`{"sub":"different-account","email":"different@example.test","id":"different-account","workspace_id":"ws-1"}`)
	_, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"})
	if err == nil || !strings.Contains(err.Error(), "browser account does not match") {
		t.Fatalf("mismatched browser account completion: %v", err)
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
		t.Fatalf("mismatched browser account produced a credential: %s", got)
	}
	connection, inspectErr := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if inspectErr != nil || connection.Status != store.ConnectionReauthRequired {
		t.Fatalf("mismatched browser account activated the connection: %+v %v", connection, inspectErr)
	}
}

// A refresh whose identity check names another account does not keep that
// account's credential: custody holds the previous one again, unusable.
func TestOAuthRefreshMismatchKeepsOnlyThePriorCredentialUnusable(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	key := CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch)
	if err := fixture.custody.Put(t.Context(), key, Credential{AccessToken: "access-token-one", RefreshToken: "refresh-token-one", TokenType: "Bearer", ExpiresAt: fixture.clock.Now().Add(-time.Second).UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	fixture.identity.Store(`{"sub":"different-account","email":"different@example.test","id":"different-account","workspace_id":"ws-1"}`)
	refreshState, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
	if err == nil || refreshState != StateReauthRequired || !strings.Contains(err.Error(), "browser account does not match") {
		t.Fatalf("mismatched refresh state=%s err=%v", refreshState, err)
	}
	record, getErr := fixture.custody.Get(t.Context(), key)
	if getErr != nil || record.Credential.AccessToken != "access-token-one" || record.State != StateReauthRequired {
		t.Fatalf("mismatched refresh overwrote the existing credential or left it usable: %+v %v", record, getErr)
	}
	if connection, inspectErr := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID); inspectErr != nil || connection.Status != store.ConnectionReauthRequired {
		t.Fatalf("mismatched refresh did not require reauthorization: %+v %v", connection, inspectErr)
	}
}

func TestOAuthLoopbackMalformedCallbackDoesNotCloseListener(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	authorizationURL, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	callbackURL, err := url.Parse(authorizationURL.Query().Get("redirect_uri"))
	if err != nil {
		t.Fatal(err)
	}
	malformed, err := fixture.server.Client().Get(callbackURL.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = malformed.Body.Close()
	if malformed.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed callback status %d", malformed.StatusCode)
	}
	wrongQuery := callbackURL.Query()
	wrongQuery.Set("state", "wrong-state")
	wrongQuery.Set("code", "authorization-code-secret")
	wrongURL := *callbackURL
	wrongURL.RawQuery = wrongQuery.Encode()
	wrongState, err := fixture.server.Client().Get(wrongURL.String())
	if err != nil {
		t.Fatal(err)
	}
	_ = wrongState.Body.Close()
	if wrongState.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong-state callback status %d", wrongState.StatusCode)
	}
	query := callbackURL.Query()
	query.Set("state", state)
	query.Set("code", "authorization-code-secret")
	callbackURL.RawQuery = query.Encode()
	completed, err := fixture.server.Client().Get(callbackURL.String())
	if err != nil {
		t.Fatalf("listener closed after malformed or wrong-state callback: %v", err)
	}
	_ = completed.Body.Close()
	if completed.StatusCode != http.StatusOK {
		t.Fatalf("valid callback after rejected callbacks status %d", completed.StatusCode)
	}
}

func TestOAuthRestartSupersedesPriorAttemptAndKeepsImmutableSnapshot(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	config := fixture.config(t, "relay")
	first, err := fixture.manager.StartAuth(t.Context(), FlowInput{Config: config, ClientSecret: "client-secret-test", RelaySecret: "first-relay-secret", TTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	firstURL, err := url.Parse(first.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	firstState := firstURL.Query().Get("state")
	secondConfig := fixture.config(t, "loopback")
	secondConfig.ClientID = "replacement-client"
	second, err := fixture.manager.StartAuth(t.Context(), FlowInput{Config: secondConfig, ClientSecret: "client-secret-test", TTL: 5 * time.Minute})
	if err != nil {
		t.Fatalf("loopback restart after the relay attempt failed: %v", err)
	}
	if second.AttemptID == first.AttemptID {
		t.Fatal("restart reused the superseded oauth attempt")
	}
	firstAttempt, err := fixture.store.InspectOAuthAttempt(t.Context(), first.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if firstAttempt.Status != "invalidated" || firstAttempt.Mode != "relay" || firstAttempt.ClientID != config.ClientID || firstAttempt.TokenEndpoint != config.TokenEndpoint || firstAttempt.RedirectURI != config.RedirectURI {
		t.Fatalf("first attempt was mutated by the replacement config: %+v", firstAttempt)
	}
	if got := fixture.custody.State(t.Context(), verifierKey(first.AttemptID)); got != StateUnavailable {
		t.Fatalf("superseded verifier remains in custody: %s", got)
	}
	if _, err = fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: first.AttemptID, State: firstState, Code: "authorization-code-secret"}); err == nil || !strings.Contains(err.Error(), "relay authentication failed") {
		t.Fatalf("superseded relay callback was validated with replacement loopback semantics: %v", err)
	}
	if fixture.tokenCalls.Load() != 0 {
		t.Fatalf("superseded callback reached token endpoint %d times", fixture.tokenCalls.Load())
	}
}

func TestOAuthRestartClosesPriorLoopbackListener(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	firstConfig := fixture.config(t, "loopback")
	first, err := fixture.manager.StartAuth(t.Context(), FlowInput{Config: firstConfig, ClientSecret: "client-secret-test", TTL: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	secondConfig := fixture.config(t, "loopback")
	secondConfig.RedirectURI = firstConfig.RedirectURI
	secondConfig.ClientID = "replacement-client"
	second, err := fixture.manager.StartAuth(t.Context(), FlowInput{Config: secondConfig, ClientSecret: "client-secret-test", TTL: 5 * time.Minute})
	if err != nil {
		t.Fatalf("restart on the same loopback redirect did not close the prior listener: %v", err)
	}
	if second.AttemptID == first.AttemptID {
		t.Fatal("restart reused the superseded oauth attempt")
	}
	firstAttempt, err := fixture.store.InspectOAuthAttempt(t.Context(), first.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if firstAttempt.Status != "invalidated" {
		t.Fatalf("prior loopback attempt status %q", firstAttempt.Status)
	}
	if got := fixture.custody.State(t.Context(), verifierKey(first.AttemptID)); got != StateUnavailable {
		t.Fatalf("prior loopback verifier remains in custody: %s", got)
	}
}

func TestOAuthRelayTimestampWindowBoundaries(t *testing.T) {
	fixture := newOAuthFixture(t, "relay")
	started, state := start(t, fixture, "relay", "relay-secret")
	attempt, err := fixture.store.InspectOAuthAttempt(t.Context(), started.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	now := fixture.clock.Now().UnixMilli()
	for _, test := range []struct {
		name  string
		delta int64
		want  bool
	}{
		{"oldest accepted boundary", -5 * 60 * 1000, true},
		{"newest accepted boundary", 60 * 1000, true},
		{"one millisecond too old", -5*60*1000 - 1, false},
		{"one millisecond too new", 60*1000 + 1, false},
	} {
		relayTime := now + test.delta
		input := CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret", RelayTime: relayTime, RelaySignature: relaySignature("relay-secret", started.AttemptID, state, fixture.connection.ConnectionID, relayTime)}
		if got := fixture.manager.relayValid(t.Context(), attempt, input, now); got != test.want {
			t.Fatalf("%s: relay validity %v want %v", test.name, got, test.want)
		}
	}
}

func TestOAuthExpiredAttemptSweepRemovesVerifierAndLoopback(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, _ := start(t, fixture, "loopback", "")
	if got := fixture.custody.State(t.Context(), verifierKey(started.AttemptID)); got != StateReady {
		t.Fatalf("initial verifier state %s", got)
	}
	fixture.clock.Add(6 * time.Minute)
	if err := fixture.manager.SweepExpiredAttempts(t.Context()); err != nil {
		t.Fatal(err)
	}
	attempt, err := fixture.store.InspectOAuthAttempt(t.Context(), started.AttemptID)
	if err != nil || attempt.Status != "expired" {
		t.Fatalf("expired attempt after sweep: %+v %v", attempt, err)
	}
	if got := fixture.custody.State(t.Context(), verifierKey(started.AttemptID)); got != StateUnavailable {
		t.Fatalf("expired verifier remains in custody: %s", got)
	}
	fixture.manager.loopbackMu.Lock()
	_, listenerPresent := fixture.manager.loopback[started.AttemptID]
	fixture.manager.loopbackMu.Unlock()
	if listenerPresent {
		t.Fatal("expired loopback listener remains registered")
	}
}

func TestFileCustodyReopensPersistedKey(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "custody")
	custody, err := OpenFileCustody(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.Put(t.Context(), "reopen-test", Credential{AccessToken: "persisted-secret", TokenType: "Bearer"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenFileCustody(dir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := reopened.Get(t.Context(), "reopen-test")
	if err != nil || record.Credential.AccessToken != "persisted-secret" {
		t.Fatalf("reopened custody record: %+v %v", record, err)
	}
}

func TestOAuthCompletionActivatesExactReauthenticationEpoch(t *testing.T) {
	fixture := newOAuthFixture(t, "loopback")
	started, state := start(t, fixture, "loopback", "")
	if _, err := fixture.store.SetConnectionStatus(t.Context(), fixture.connection.ConnectionID, store.ConnectionReauthRequired, "test reauthentication", 1500); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: fixture.connection.ConnectionID, AttemptID: started.AttemptID, State: state, Code: "authorization-code-secret"}); err != nil {
		t.Fatal(err)
	}
	connection, err := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
	if err != nil || connection.Status != store.ConnectionActive || connection.HealthState != StateReady || connection.AccountEpoch != fixture.connection.AccountEpoch {
		t.Fatalf("reauthentication epoch did not activate exactly: %+v %v", connection, err)
	}
}

func putSettlementProofReference(t *testing.T, fixture oauthFixture, requestID string, version int64) (store.ProviderQuestion, string) {
	t.Helper()
	question, created, err := fixture.store.RaiseProviderQuestion(t.Context(), store.ProviderQuestionInput{ConnectionID: fixture.connection.ConnectionID, ProviderRequestID: requestID, ProviderRequestVersion: version, ProviderAction: "provider.confirm", Target: []byte(`{}`), Choices: []string{"allow", "decline"}, PriorCompletedStepReceipts: []byte(`[]`)}, 1000)
	if err != nil || !created {
		t.Fatalf("raise settlement proof cleanup question: %+v created=%v err=%v", question, created, err)
	}
	remoteKey := "remote-" + requestID
	ref := store.SettlementProofRefParts(question.ConnectionID, question.AccountEpoch, question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, remoteKey)
	setStoredSettlementProofRef(t, fixture, question.QuestionID, remoteKey, ref)
	if err = fixture.custody.Put(t.Context(), ref, Credential{AccessToken: "test-only-proof-" + requestID, TokenType: "settlement-proof"}); err != nil {
		t.Fatal(err)
	}
	return question, ref
}

func setStoredSettlementProofRef(t *testing.T, fixture oauthFixture, questionID, remoteKey, ref string) {
	t.Helper()
	if err := fixture.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", fixture.storePath)
	if err != nil {
		t.Fatal(err)
	}
	_, execErr := db.Exec(`UPDATE provider_questions SET state='allowed',settlement_remote_key=?,settlement_receipt_ref=?,settlement_receipt_json='{}' WHERE question_id=?`, remoteKey, ref, questionID)
	closeErr := db.Close()
	if execErr != nil {
		t.Fatal(execErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}

func TestSettlementProofCustodyDeletedOnEpochReplacementAndRemoval(t *testing.T) {
	t.Run("epoch replacement deletes obsolete proof and preserves active epoch proof", func(t *testing.T) {
		fixture := newOAuthFixture(t, "loopback")
		_, oldRef := putSettlementProofReference(t, fixture, "rq-old-epoch", 1)
		spec := store.ConnectionSpec{Provider: "google", AccountID: "acct", AccountLabel: "Account", ServerURL: fixture.server.URL, SupportedActions: []string{"google.docs.read"}, EventCapabilities: []string{}}
		replaced, err := fixture.store.ReplaceConnectionAccount(t.Context(), fixture.connection.ConnectionID, spec, 1500)
		if err != nil {
			t.Fatal(err)
		}
		if err = fixture.manager.DiscardEpoch(t.Context(), fixture.connection.ConnectionID, fixture.connection.AccountEpoch); err != nil {
			t.Fatal(err)
		}
		if got := fixture.custody.State(t.Context(), oldRef); got != StateUnavailable {
			t.Fatalf("obsolete epoch proof state %s", got)
		}

		if err = fixture.store.ActivateConnectionForEpoch(t.Context(), fixture.connection.ConnectionID, replaced.AccountEpoch, "test activation", 1600); err != nil {
			t.Fatal(err)
		}
		_, activeRef := putSettlementProofReference(t, fixture, "rq-active-epoch", 1)
		if err = fixture.manager.DiscardEpoch(t.Context(), fixture.connection.ConnectionID, fixture.connection.AccountEpoch); err != nil {
			t.Fatal(err)
		}
		if got := fixture.custody.State(t.Context(), activeRef); got != StateReady {
			t.Fatalf("active epoch proof was not preserved: state %s", got)
		}
	})

	t.Run("connection removal deletes every historical proof", func(t *testing.T) {
		fixture := newOAuthFixture(t, "loopback")
		_, oldRef := putSettlementProofReference(t, fixture, "rq-removal-old", 1)
		spec := store.ConnectionSpec{Provider: "google", AccountID: "acct", AccountLabel: "Account", ServerURL: fixture.server.URL, SupportedActions: []string{"google.docs.read"}, EventCapabilities: []string{}}
		replaced, err := fixture.store.ReplaceConnectionAccount(t.Context(), fixture.connection.ConnectionID, spec, 1400)
		if err != nil {
			t.Fatal(err)
		}
		if err = fixture.store.ActivateConnectionForEpoch(t.Context(), fixture.connection.ConnectionID, replaced.AccountEpoch, "test activation", 1450); err != nil {
			t.Fatal(err)
		}
		_, activeRef := putSettlementProofReference(t, fixture, "rq-removal-active", 1)
		if _, err := fixture.store.RemoveConnection(t.Context(), fixture.connection.ConnectionID, 1500); err != nil {
			t.Fatal(err)
		}
		if err := fixture.manager.DiscardConnection(t.Context(), fixture.connection.ConnectionID, replaced.AccountEpoch); err != nil {
			t.Fatal(err)
		}
		for _, ref := range []string{oldRef, activeRef} {
			if got := fixture.custody.State(t.Context(), ref); got != StateUnavailable {
				t.Fatalf("removed connection historical proof %s state %s", ref, got)
			}
		}
	})

	t.Run("stale substituted old-epoch ref cannot delete active proof", func(t *testing.T) {
		fixture := newOAuthFixture(t, "loopback")
		_, genuineOldRef := putSettlementProofReference(t, fixture, "rq-old-genuine", 1)
		staleQuestion, _ := putSettlementProofReference(t, fixture, "rq-old-stale", 1)
		spec := store.ConnectionSpec{Provider: "google", AccountID: "acct", AccountLabel: "Account", ServerURL: fixture.server.URL, SupportedActions: []string{"google.docs.read"}, EventCapabilities: []string{}}
		replaced, err := fixture.store.ReplaceConnectionAccount(t.Context(), fixture.connection.ConnectionID, spec, 1500)
		if err != nil {
			t.Fatal(err)
		}
		if err = fixture.store.ActivateConnectionForEpoch(t.Context(), fixture.connection.ConnectionID, replaced.AccountEpoch, "test activation", 1600); err != nil {
			t.Fatal(err)
		}
		_, activeRef := putSettlementProofReference(t, fixture, "rq-active-epoch", 1)
		setStoredSettlementProofRef(t, fixture, staleQuestion.QuestionID, "remote-rq-old-stale", activeRef)
		if err = fixture.manager.DiscardEpoch(t.Context(), fixture.connection.ConnectionID, fixture.connection.AccountEpoch); err != nil {
			t.Fatal(err)
		}
		if got := fixture.custody.State(t.Context(), genuineOldRef); got != StateUnavailable {
			t.Fatalf("genuine obsolete epoch proof state %s", got)
		}
		if got := fixture.custody.State(t.Context(), activeRef); got != StateReady {
			t.Fatalf("substituted old-epoch ref deleted the active proof: state %s", got)
		}
	})

	t.Run("wrong-role custody at derived proof ref is never deleted as a proof", func(t *testing.T) {
		fixture := newOAuthFixture(t, "loopback")
		_, proofRef := putSettlementProofReference(t, fixture, "rq-wrong-role", 1)
		if err := fixture.custody.Put(t.Context(), proofRef, Credential{AccessToken: "test-only-oauth-credential", TokenType: "Bearer"}); err != nil {
			t.Fatal(err)
		}
		if err := fixture.manager.DiscardEpoch(t.Context(), fixture.connection.ConnectionID, fixture.connection.AccountEpoch); err != nil {
			t.Fatal(err)
		}
		if got := fixture.custody.State(t.Context(), proofRef); got != StateReady {
			t.Fatalf("wrong-role credential was deleted through a settlement proof ref: state %s", got)
		}
	})
}
