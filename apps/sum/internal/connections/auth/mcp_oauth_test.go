package auth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth/mcpauthtest"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// wireRecord is one request Sum's OAuth client put on the wire.
type wireRecord struct {
	host          string
	path          string
	authorization string
	body          string
}

// wireRecorder wraps the client transport and records every request, so
// tests can prove where Sum sent its access token and that it reached no
// other host.
type wireRecorder struct {
	base     http.RoundTripper
	mu       sync.Mutex
	requests []wireRecord
}

func (r *wireRecorder) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		body, _ = io.ReadAll(request.Body)
		request.Body = io.NopCloser(bytes.NewReader(body))
	}
	r.mu.Lock()
	r.requests = append(r.requests, wireRecord{host: request.URL.Host, path: request.URL.Path, authorization: request.Header.Get("Authorization"), body: string(body)})
	r.mu.Unlock()
	return r.base.RoundTrip(request)
}

func (r *wireRecorder) all() []wireRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]wireRecord{}, r.requests...)
}

type hostedFixture struct {
	fake       *mcpauthtest.Fake
	store      *store.Store
	custody    *FileCustody
	manager    *Manager
	connection store.Connection
	clock      *mutableClock
	wire       *wireRecorder
	client     *http.Client
	redirect   string
}

// hostedState is the durable state hosted fixtures share. Opening a store
// runs the full schema migration, so a table test opens one and gives each
// case its own connection, fake, and manager.
type hostedState struct {
	root    string
	store   *store.Store
	custody *FileCustody
	clock   *mutableClock
}

func newHostedState(t *testing.T) hostedState {
	t.Helper()
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	clock := &mutableClock{now: time.UnixMilli(1_700_000_000_000)}
	custody, err := OpenFileCustodyAt(filepath.Join(root, "custody"), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	return hostedState{root: root, store: st, custody: custody, clock: clock}
}

func newHostedFixture(t *testing.T, configure func(*mcpauthtest.Fake), spec func(*store.ConnectionSpec)) hostedFixture {
	t.Helper()
	return newHostedFixtureIn(t, newHostedState(t), configure, spec)
}

func newHostedFixtureIn(t *testing.T, state hostedState, configure func(*mcpauthtest.Fake), spec func(*store.ConnectionSpec)) hostedFixture {
	t.Helper()
	fake := mcpauthtest.New(t, mcpauthtest.Options{TLS: true})
	if configure != nil {
		configure(fake)
	}
	st, custody, clock := state.store, state.custody, state.clock
	connectionSpec := store.ConnectionSpec{Provider: "notion", AccountID: "user-1", AccountLabel: "Operations", WorkspaceID: "ws-1", WorkspaceLabel: "Operations", ServerURL: fake.ResourceURL(), SupportedActions: []string{"notion.read_page"}, EventCapabilities: []string{}}
	if spec != nil {
		spec(&connectionSpec)
	}
	connection, err := st.RegisterConnection(t.Context(), connectionSpec, 1000)
	if err != nil {
		t.Fatal(err)
	}
	client := *fake.Client()
	wire := &wireRecorder{base: client.Transport}
	client.Transport = wire
	manager := NewManager(st, custody, &client, clock.Now)
	t.Cleanup(func() { _ = manager.Close() })
	return hostedFixture{fake: fake, store: st, custody: custody, manager: manager, connection: connection, clock: clock, wire: wire, client: &client, redirect: loopbackRedirectURI(t)}
}

func (f hostedFixture) startInput(register bool) FlowInput {
	return FlowInput{Config: store.OAuthConfig{ConnectionID: f.connection.ConnectionID, AccountEpoch: f.connection.AccountEpoch, Provider: f.connection.Provider, RedirectURI: f.redirect, Scopes: []string{}, Mode: "loopback"}, TTL: 5 * time.Minute, RegisterClient: register}
}

func (f hostedFixture) start(t *testing.T, register bool) StartResult {
	t.Helper()
	started, err := f.manager.StartAuth(t.Context(), f.startInput(register))
	if err != nil {
		t.Fatal(err)
	}
	return started
}

func (f hostedFixture) authorize(t *testing.T, started StartResult) url.Values {
	t.Helper()
	redirect, err := f.fake.Authorize(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	return redirect.Query()
}

func (f hostedFixture) complete(t *testing.T, started StartResult, query url.Values) error {
	t.Helper()
	_, err := f.manager.CompleteAuth(t.Context(), CallbackInput{ConnectionID: f.connection.ConnectionID, AttemptID: started.AttemptID, State: query.Get("state"), Code: query.Get("code"), Issuer: query.Get("iss")})
	return err
}

func (f hostedFixture) connect(t *testing.T) {
	t.Helper()
	started := f.start(t, false)
	if err := f.complete(t, started, f.authorize(t, started)); err != nil {
		t.Fatal(err)
	}
}

func (f hostedFixture) credential(t *testing.T) Credential {
	t.Helper()
	record, err := f.custody.Get(t.Context(), CredentialKey(f.connection.ConnectionID, f.connection.AccountEpoch))
	if err != nil {
		t.Fatal(err)
	}
	return record.Credential
}

func (f hostedFixture) fakeRequests(path string) []mcpauthtest.Request {
	var matched []mcpauthtest.Request
	for _, request := range f.fake.Requests() {
		if request.Path == path {
			matched = append(matched, request)
		}
	}
	return matched
}

func hostOf(t *testing.T, raw string) string {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Host
}

func TestHostedMCPAuthorizationDiscoversRegistersAuthorizesAndRefreshes(t *testing.T) {
	fixture := newHostedFixture(t, nil, nil)
	resourceHost := hostOf(t, fixture.fake.ResourceURL())
	issuerHost := hostOf(t, fixture.fake.Issuer())
	if resourceHost == issuerHost {
		t.Fatal("fixture must separate the resource and authorization server hosts")
	}

	started := fixture.start(t, false)
	if started.ClientRegistration != ClientRegistered || fixture.fake.Registrations() != 1 {
		t.Fatalf("first start: registration %q, %d registrations", started.ClientRegistration, fixture.fake.Registrations())
	}
	// Discovery began with one unauthenticated request to the MCP endpoint.
	wire := fixture.wire.all()
	if len(wire) < 4 || wire[0].host != resourceHost || wire[0].path != "/mcp" || wire[0].authorization != "" {
		t.Fatalf("discovery did not start with an unauthenticated MCP probe: %+v", wire)
	}
	authorization, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	query := authorization.Query()
	if authorization.Host != issuerHost || authorization.Path != "/authorize" {
		t.Fatalf("authorization URL is not the discovered endpoint: %s", started.AuthorizationURL)
	}
	if query.Get("resource") != fixture.fake.ResourceURL() || query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" || query.Get("response_type") != "code" || query.Get("scope") != "default" || !strings.HasPrefix(query.Get("client_id"), "mcpauthtest-client-") {
		t.Fatalf("authorization request parameters: %v", query)
	}
	// Until an authorization completes, the registration lives only on its
	// attempt: nothing a refresh reads has changed.
	if config, loadErr := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID); loadErr == nil {
		t.Fatalf("start wrote the refresh config before completion: %+v", config)
	}
	attempt, err := fixture.store.InspectOAuthAttempt(t.Context(), started.AttemptID)
	if err != nil || attempt.ClientID != query.Get("client_id") || attempt.Issuer != fixture.fake.Issuer() || attempt.Resource != fixture.fake.ResourceURL() {
		t.Fatalf("attempt registration: %+v %v", attempt, err)
	}

	redirect := fixture.authorize(t, started)
	if redirect.Get("iss") != fixture.fake.Issuer() {
		t.Fatalf("fake did not send iss: %v", redirect)
	}
	if err = fixture.complete(t, started, redirect); err != nil {
		t.Fatal(err)
	}
	config, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || config.Issuer != fixture.fake.Issuer() || config.Resource != fixture.fake.ResourceURL() || !config.IssuerParameterRequired || config.IdentityEndpoint != "" || config.HasClientSecret || config.ClientID != query.Get("client_id") || config.TokenEndpoint != attempt.TokenEndpoint {
		t.Fatalf("config promoted at completion: %+v %v", config, err)
	}
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateReady {
		t.Fatalf("credential state after completion: %s", got)
	}
	exchange := fixture.fakeRequests("/token")
	if len(exchange) != 1 || exchange[0].Form.Get("grant_type") != "authorization_code" || exchange[0].Form.Get("resource") != fixture.fake.ResourceURL() || exchange[0].Form.Get("code_verifier") == "" || exchange[0].Form.Get("client_secret") != "" || exchange[0].Authorization != "" {
		t.Fatalf("code exchange request: %+v", exchange)
	}

	// The stored access token authorizes an MCP request at the resource.
	first := fixture.credential(t)
	if first.TokenType != "Bearer" || !fixture.fake.AccessTokenValid(first.AccessToken) {
		t.Fatalf("stored credential is not a live bearer token: %+v", first.TokenType)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fixture.fake.ResourceURL(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", first.TokenType+" "+first.AccessToken)
	response, err := fixture.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("MCP request with the stored bearer token: %d", response.StatusCode)
	}

	// Expiry drives a refresh that carries the resource, rotates the refresh
	// token, and stores the rotated token.
	fixture.clock.Add(2 * time.Hour)
	if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateExpired {
		t.Fatalf("credential state after expires_in elapsed: %s", got)
	}
	if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err != nil || state != StateReady {
		t.Fatalf("refresh: %s %v", state, err)
	}
	refresh := fixture.fakeRequests("/token")[1]
	if refresh.Form.Get("grant_type") != "refresh_token" || refresh.Form.Get("resource") != fixture.fake.ResourceURL() || refresh.Form.Get("refresh_token") != first.RefreshToken || refresh.Form.Get("client_id") != config.ClientID {
		t.Fatalf("refresh request: %+v", refresh)
	}
	second := fixture.credential(t)
	if second.AccessToken == first.AccessToken || second.RefreshToken == first.RefreshToken || second.RefreshToken == "" || !fixture.fake.AccessTokenValid(second.AccessToken) {
		t.Fatal("refresh did not store the rotated access and refresh tokens")
	}
	if second.ExpiresAt != fixture.clock.Now().Add(time.Hour).UnixMilli() {
		t.Fatalf("refresh did not honor expires_in: %d", second.ExpiresAt)
	}
	if fixture.fake.Registrations() != 1 || fixture.fake.GrantRevoked() {
		t.Fatal("refresh registered again or replayed a rotated refresh token")
	}

	// Every request went to the MCP resource or the discovered authorization
	// server, and access tokens went only to the MCP resource.
	accessTokens := []string{first.AccessToken, second.AccessToken}
	for _, record := range fixture.wire.all() {
		if record.host != resourceHost && record.host != issuerHost {
			t.Fatalf("OAuth client contacted an undiscovered host: %+v", record)
		}
		for _, token := range accessTokens {
			if strings.Contains(record.body, token) {
				t.Fatalf("access token appeared in a request body to %s%s", record.host, record.path)
			}
			if strings.Contains(record.authorization, token) && record.host != resourceHost {
				t.Fatalf("access token was sent to %s%s", record.host, record.path)
			}
		}
		if record.host == issuerHost && record.authorization != "" {
			t.Fatalf("authorization server received an Authorization header at %s", record.path)
		}
	}
}

func TestHostedMCPReauthorizationReusesTheRegisteredClient(t *testing.T) {
	fixture := newHostedFixture(t, nil, nil)
	fixture.connect(t)
	firstClient, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	// Reauthorizing on the same loopback redirect right after a completion
	// reuses the client and can bind the same port.
	again := fixture.start(t, false)
	if again.ClientRegistration != ClientReused || fixture.fake.Registrations() != 1 {
		t.Fatalf("reauthorization: %q with %d registrations", again.ClientRegistration, fixture.fake.Registrations())
	}
	if err = fixture.complete(t, again, fixture.authorize(t, again)); err != nil {
		t.Fatal(err)
	}
	reused, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || reused.ClientID != firstClient.ClientID {
		t.Fatalf("reused client changed: %+v %v", reused, err)
	}

	// A different redirect URI is refused rather than registered silently.
	other := fixture.startInput(false)
	other.Config.RedirectURI = loopbackRedirectURI(t)
	if _, err = fixture.manager.StartAuth(t.Context(), other); err == nil || !strings.Contains(err.Error(), "allows only the redirect URI") {
		t.Fatalf("redirect change on a registered client: %v", err)
	}
	if fixture.fake.Registrations() != 1 {
		t.Fatal("a redirect change registered a new client without being asked")
	}

	// The operator can explicitly replace the registration.
	replaced := fixture.start(t, true)
	if replaced.ClientRegistration != ClientRegistered || fixture.fake.Registrations() != 2 {
		t.Fatalf("explicit re-registration: %q with %d registrations", replaced.ClientRegistration, fixture.fake.Registrations())
	}
	live, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || live.ClientID != firstClient.ClientID {
		t.Fatalf("an uncompleted re-registration changed the live client: %+v %v", live, err)
	}
	// The next start reuses the pending registration instead of registering
	// again.
	pending := fixture.start(t, false)
	if pending.ClientRegistration != ClientReused || fixture.fake.Registrations() != 2 {
		t.Fatalf("start after an uncompleted re-registration: %q with %d registrations", pending.ClientRegistration, fixture.fake.Registrations())
	}
	pendingAttempt, err := fixture.store.InspectOAuthAttempt(t.Context(), pending.AttemptID)
	if err != nil || pendingAttempt.ClientID == firstClient.ClientID {
		t.Fatalf("start after an uncompleted re-registration used the old client: %+v %v", pendingAttempt, err)
	}
	if err = fixture.complete(t, pending, fixture.authorize(t, pending)); err != nil {
		t.Fatal(err)
	}
	current, err := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID)
	if err != nil || current.ClientID != pendingAttempt.ClientID {
		t.Fatalf("completion did not promote the new client: %+v %v", current, err)
	}
}

func TestHostedMCPReauthorizationRefusesAChangedAuthorizationServer(t *testing.T) {
	fixture := newHostedFixture(t, nil, nil)
	fixture.connect(t)
	issuer := fixture.fake.Issuer() + "/tenant"
	fixture.fake.MutateProtectedResource = func(document map[string]any) { document["authorization_servers"] = []any{issuer} }
	fixture.fake.MutateAuthorizationServer = func(document map[string]any) { document["issuer"] = issuer }
	// The fake serves its metadata only at the root well-known path, so the
	// path-inserted lookup for the new issuer fails; either way the stored
	// client is not reused against another authorization server.
	if _, err := fixture.manager.StartAuth(t.Context(), fixture.startInput(false)); err == nil {
		t.Fatal("reauthorization against a different authorization server succeeded")
	}
	if fixture.fake.Registrations() != 1 {
		t.Fatal("a changed authorization server triggered a silent registration")
	}
}

func TestHostedMCPDiscoveryFailsClosed(t *testing.T) {
	oversized := append([]byte(`{"resource":"`), bytes.Repeat([]byte("x"), mcpMetadataLimit)...)
	oversized = append(oversized, []byte(`"}`)...)
	cases := []struct {
		name      string
		configure func(*mcpauthtest.Fake)
		want      string
	}{
		{"resource mismatch", func(f *mcpauthtest.Fake) {
			f.MutateProtectedResource = func(d map[string]any) { d["resource"] = "https://other.example.test/mcp" }
		}, "describes a different resource"},
		{"issuer mismatch", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { d["issuer"] = "https://other.example.test" }
		}, "issuer does not match"},
		{"non-HTTPS token endpoint", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { d["token_endpoint"] = "http://auth.example.test/token" }
		}, "token endpoint must use HTTPS"},
		{"cleartext loopback endpoint behind an HTTPS server", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { d["authorization_endpoint"] = "http://127.0.0.1:9/authorize" }
		}, "authorization endpoint must use HTTPS"},
		{"non-HTTPS registration endpoint", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { d["registration_endpoint"] = "http://auth.example.test/register" }
		}, "registration endpoint must use HTTPS"},
		{"missing S256", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { delete(d, "code_challenge_methods_supported") }
		}, "PKCE S256"},
		{"plain PKCE only", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { d["code_challenge_methods_supported"] = []any{"plain"} }
		}, "PKCE S256"},
		{"no dynamic client registration", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { delete(d, "registration_endpoint") }
		}, "no dynamic client registration"},
		{"no public clients", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { d["token_endpoint_auth_methods_supported"] = []any{"client_secret_basic"} }
		}, "does not accept public clients"},
		{"no code response type", func(f *mcpauthtest.Fake) {
			f.MutateAuthorizationServer = func(d map[string]any) { d["response_types_supported"] = []any{"token"} }
		}, "authorization code response type"},
		{"two authorization servers", func(f *mcpauthtest.Fake) {
			f.MutateProtectedResource = func(d map[string]any) {
				d["authorization_servers"] = append(d["authorization_servers"].([]any), "https://other.example.test")
			}
		}, "exactly one authorization server"},
		{"no authorization server", func(f *mcpauthtest.Fake) {
			f.MutateProtectedResource = func(d map[string]any) { delete(d, "authorization_servers") }
		}, "exactly one authorization server"},
		{"no header bearer method", func(f *mcpauthtest.Fake) {
			f.MutateProtectedResource = func(d map[string]any) { d["bearer_methods_supported"] = []any{"body"} }
		}, "Authorization header"},
		{"challenge without resource_metadata", func(f *mcpauthtest.Fake) { f.Challenge = `Bearer realm="OAuth", scope="default"` }, "named no resource_metadata"},
		{"no challenge", func(f *mcpauthtest.Fake) { f.Challenge = "-" }, "no Bearer challenge"},
		{"cleartext resource metadata URL", func(f *mcpauthtest.Fake) {
			f.Challenge = `Bearer resource_metadata="http://metadata.example.test/.well-known/oauth-protected-resource/mcp"`
		}, "protected-resource metadata URL must use HTTPS"},
		{"server without authorization", func(f *mcpauthtest.Fake) { f.ProbeStatus = http.StatusOK }, "without requiring authorization"},
		{"server error instead of challenge", func(f *mcpauthtest.Fake) { f.ProbeStatus = http.StatusBadGateway }, "status 502"},
		{"oversized resource metadata", func(f *mcpauthtest.Fake) { f.ProtectedResourceBody = oversized }, "exceeded"},
		{"malformed resource metadata", func(f *mcpauthtest.Fake) { f.ProtectedResourceBody = []byte(`{"resource":`) }, "not a valid metadata document"},
		{"mistyped resource metadata", func(f *mcpauthtest.Fake) {
			f.ProtectedResourceBody = []byte(`{"resource":["https://example.test/mcp"],"authorization_servers":"https://example.test"}`)
		}, "not a valid metadata document"},
		{"redirected resource metadata", func(f *mcpauthtest.Fake) { f.ProtectedResourceStatus = http.StatusFound }, "status 302"},
	}
	state := newHostedState(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newHostedFixtureIn(t, state, tc.configure, nil)
			_, err := fixture.manager.StartAuth(t.Context(), fixture.startInput(false))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("StartAuth error %v, want %q", err, tc.want)
			}
			if fixture.fake.Registrations() != 0 || len(fixture.fakeRequests("/token")) != 0 || len(fixture.fakeRequests("/elsewhere")) != 0 {
				t.Fatal("a failed discovery registered a client, requested a token, or followed a redirect")
			}
			if attempts, listErr := fixture.store.ListOAuthAttempts(t.Context(), fixture.connection.ConnectionID, ""); listErr != nil || len(attempts) != 0 {
				t.Fatalf("a failed discovery created an authorization attempt: %+v %v", attempts, listErr)
			}
			if _, loadErr := fixture.store.LoadOAuthConfig(t.Context(), fixture.connection.ConnectionID); loadErr == nil {
				t.Fatal("a failed discovery persisted an OAuth configuration")
			}
		})
	}
}

func TestHostedMCPFakeRejectsRequestsWithoutResource(t *testing.T) {
	fixture := newHostedFixture(t, nil, nil)
	started := fixture.start(t, false)
	authorization, err := url.Parse(started.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	query := authorization.Query()
	query.Del("resource")
	authorization.RawQuery = query.Encode()
	if _, err = fixture.fake.Authorize(authorization.String()); err == nil || !strings.Contains(err.Error(), "invalid_target") {
		t.Fatalf("authorization without resource: %v", err)
	}
	redirect := fixture.authorize(t, started)
	form := url.Values{"grant_type": {"authorization_code"}, "code": {redirect.Get("code")}, "client_id": {query.Get("client_id")}, "redirect_uri": {fixture.redirect}, "code_verifier": {"unused"}}
	response, err := fixture.client.PostForm(fixture.fake.Issuer()+"/token", form)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "invalid_target") {
		t.Fatalf("token request without resource: %d %s", response.StatusCode, body)
	}
}

func TestHostedMCPCallbackChecksTheAuthorizationResponseIssuer(t *testing.T) {
	state := newHostedState(t)
	t.Run("mismatched iss", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, nil, nil)
		started := fixture.start(t, false)
		query := fixture.authorize(t, started)
		query.Set("iss", "https://attacker.example.test")
		if err := fixture.complete(t, started, query); err == nil || !strings.Contains(err.Error(), "different issuer") || !strings.Contains(err.Error(), "attempt is now used up") || !strings.Contains(err.Error(), "run oauth start again") {
			t.Fatalf("mismatched iss: %v", err)
		}
		if len(fixture.fakeRequests("/token")) != 0 {
			t.Fatal("a mismatched iss reached the token endpoint")
		}
		if _, err := fixture.custody.Get(t.Context(), verifierKey(started.AttemptID)); err == nil {
			t.Fatal("a rejected callback left its PKCE verifier in custody")
		}
		// The attempt is consumed: replaying the code with the right iss fails.
		query.Set("iss", fixture.fake.Issuer())
		if err := fixture.complete(t, started, query); !errors.Is(err, store.ErrOAuthCallbackRejected) {
			t.Fatalf("replay after a mismatched iss: %v", err)
		}
		if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
			t.Fatalf("credential stored after a mismatched iss: %s", got)
		}
	})
	t.Run("missing iss the server promises", func(t *testing.T) {
		omitted := ""
		fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) { f.IssuerParameter = &omitted }, nil)
		started := fixture.start(t, false)
		if err := fixture.complete(t, started, fixture.authorize(t, started)); err == nil || !strings.Contains(err.Error(), "omitted the issuer") || !strings.Contains(err.Error(), "attempt is now used up") || !strings.Contains(err.Error(), "--redirect-url-stdin") {
			t.Fatalf("missing iss: %v", err)
		}
		if len(fixture.fakeRequests("/token")) != 0 {
			t.Fatal("a missing iss reached the token endpoint")
		}
	})
	t.Run("absent iss when not advertised", func(t *testing.T) {
		omitted := ""
		fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) {
			f.IssuerParameter = &omitted
			f.MutateAuthorizationServer = func(d map[string]any) { delete(d, "authorization_response_iss_parameter_supported") }
		}, nil)
		started := fixture.start(t, false)
		if err := fixture.complete(t, started, fixture.authorize(t, started)); err != nil {
			t.Fatalf("absent iss from a server that does not promise it: %v", err)
		}
	})
}

func TestHostedMCPIdentityComesFromTheTokenResponse(t *testing.T) {
	cases := []struct {
		name     string
		identity map[string]any
		want     string
	}{
		{"no identity", map[string]any{}, "carried no user and workspace identity"},
		{"no workspace", map[string]any{"user_id": "user-1"}, "carried no user and workspace identity"},
		{"empty user id", map[string]any{"user_id": "", "workspace_id": "ws-1"}, "carried no user and workspace identity"},
		{"empty workspace id", map[string]any{"user_id": "user-1", "workspace_id": ""}, "carried no user and workspace identity"},
		{"null user id", map[string]any{"user_id": nil, "workspace_id": "ws-1"}, "carried no user and workspace identity"},
		{"null workspace id", map[string]any{"user_id": "user-1", "workspace_id": nil}, "carried no user and workspace identity"},
		{"other user", map[string]any{"user_id": "user-2", "workspace_id": "ws-1"}, "browser account does not match"},
		{"other workspace", map[string]any{"user_id": "user-1", "workspace_id": "ws-2"}, "workspace does not match"},
	}
	state := newHostedState(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) { f.Identity = tc.identity }, nil)
			started := fixture.start(t, false)
			if err := fixture.complete(t, started, fixture.authorize(t, started)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("identity %v: %v", tc.identity, err)
			}
			if got := fixture.manager.CredentialState(t.Context(), fixture.connection.ConnectionID); got != StateUnavailable {
				t.Fatalf("credential stored despite identity %v: %s", tc.identity, got)
			}
			connection, err := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
			if err != nil || connection.HealthState == StateReady {
				t.Fatalf("connection became healthy despite identity %v: %+v %v", tc.identity, connection.HealthState, err)
			}
		})
	}
	t.Run("connection naming only one of member and workspace", func(t *testing.T) {
		for _, spec := range []store.ConnectionSpec{
			{Provider: "notion", AccountID: "user-1", AccountLabel: "Operations", ServerURL: "https://mcp.example.test/mcp", SupportedActions: []string{"notion.read_page"}, EventCapabilities: []string{}},
			{Provider: "notion", AccountLabel: "Operations", WorkspaceID: "ws-1", ServerURL: "https://mcp.example.test/mcp", SupportedActions: []string{"notion.read_page"}, EventCapabilities: []string{}},
		} {
			if _, err := state.store.RegisterConnection(t.Context(), spec, 1000); err == nil || !strings.Contains(err.Error(), "both its account id and workspace id, or neither") {
				t.Fatalf("hosted connection with account %q workspace %q: %v", spec.AccountID, spec.WorkspaceID, err)
			}
		}
	})
}

func TestHostedMCPRefreshFailuresRequireReauthorization(t *testing.T) {
	state := newHostedState(t)
	t.Run("invalid_grant is terminal", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, nil, nil)
		fixture.connect(t)
		credential := fixture.credential(t)
		credential.RefreshToken = "mcpauthtest-refresh-secret-unknown"
		if err := fixture.custody.Put(t.Context(), CredentialKey(fixture.connection.ConnectionID, fixture.connection.AccountEpoch), credential); err != nil {
			t.Fatal(err)
		}
		fixture.clock.Add(2 * time.Hour)
		if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); err == nil || state != StateReauthRequired {
			t.Fatalf("invalid_grant refresh: %s %v", state, err)
		}
		requests := len(fixture.fakeRequests("/token"))
		if state, _ := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); state == StateReady {
			t.Fatal("a dead grant refreshed again")
		}
		if len(fixture.fakeRequests("/token")) != requests {
			t.Fatal("refresh retried a dead grant")
		}
		connection, err := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
		if err != nil || connection.Status != store.ConnectionReauthRequired {
			t.Fatalf("connection after invalid_grant: %+v %v", connection.Status, err)
		}
	})
	t.Run("rejected client is not re-registered silently", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, nil, nil)
		fixture.connect(t)
		fixture.fake.RejectClients()
		fixture.clock.Add(2 * time.Hour)
		state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID)
		if state != StateReauthRequired || err == nil || !strings.Contains(err.Error(), "--register-client") {
			t.Fatalf("refresh with a rejected client: %s %v", state, err)
		}
		if fixture.fake.Registrations() != 1 {
			t.Fatal("a rejected client was replaced without the operator asking")
		}
		connection, err := fixture.store.InspectConnection(t.Context(), fixture.connection.ConnectionID)
		if err != nil || connection.Status != store.ConnectionReauthRequired || !strings.Contains(connection.HealthReason, "--register-client") {
			t.Fatalf("connection after a rejected client: %+v %v", connection, err)
		}
		// Reauthorizing with the rejected client fails at the provider; the
		// explicit re-registration recovers.
		replaced := fixture.start(t, true)
		if err = fixture.complete(t, replaced, fixture.authorize(t, replaced)); err != nil {
			t.Fatal(err)
		}
		if fixture.fake.Registrations() != 2 {
			t.Fatalf("explicit re-registration count: %d", fixture.fake.Registrations())
		}
	})
	t.Run("refreshed identity mismatch is not stored", func(t *testing.T) {
		fixture := newHostedFixtureIn(t, state, func(f *mcpauthtest.Fake) {
			f.RefreshIdentity = map[string]any{"user_id": "user-1", "workspace_id": "ws-other"}
		}, nil)
		fixture.connect(t)
		before := fixture.credential(t)
		fixture.clock.Add(2 * time.Hour)
		if state, err := fixture.manager.Refresh(t.Context(), fixture.connection.ConnectionID); state != StateReauthRequired || err == nil {
			t.Fatalf("refresh into another workspace: %s %v", state, err)
		}
		if after := fixture.credential(t); after.AccessToken != before.AccessToken || after.RefreshToken != before.RefreshToken {
			t.Fatal("a refreshed credential for another workspace was stored")
		}
	})
}

func TestHostedMCPRefusesOperatorConfiguredOAuthInputs(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*FlowInput)
	}{
		{"client id", func(input *FlowInput) { input.Config.ClientID = "client" }},
		{"authorization endpoint", func(input *FlowInput) { input.Config.AuthEndpoint = "https://api.example.test/v1/oauth/authorize" }},
		{"token endpoint", func(input *FlowInput) { input.Config.TokenEndpoint = "https://api.example.test/v1/oauth/token" }},
		{"identity endpoint", func(input *FlowInput) { input.Config.IdentityEndpoint = "https://api.example.test/v1/users/me" }},
		{"scopes", func(input *FlowInput) { input.Config.Scopes = []string{"read"} }},
		{"client secret", func(input *FlowInput) { input.ClientSecret = "client-secret-test" }},
	}
	state := newHostedState(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newHostedFixtureIn(t, state, nil, nil)
			input := fixture.startInput(false)
			tc.mutate(&input)
			if _, err := fixture.manager.StartAuth(t.Context(), input); err == nil || !strings.Contains(err.Error(), "discover their authorization server") {
				t.Fatalf("operator OAuth input for a hosted MCP connection: %v", err)
			}
			if len(fixture.wire.all()) != 0 {
				t.Fatal("refused input reached the network")
			}
		})
	}
	t.Run("client registration for operator-configured OAuth", func(t *testing.T) {
		fixture := newOAuthFixture(t, "loopback")
		input := FlowInput{Config: fixture.config(t, "loopback"), RegisterClient: true}
		if _, err := fixture.manager.StartAuth(t.Context(), input); err == nil || !strings.Contains(err.Error(), "only to hosted MCP") {
			t.Fatalf("client registration for google: %v", err)
		}
	})
}

func TestRegisterMCPClientRefusesNonPublicOrIncompleteRegistrations(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"client secret issued", http.StatusCreated, `{"client_id":"c","client_secret":"s","token_endpoint_auth_method":"none"}`, "confidential client"},
		{"other auth method", http.StatusCreated, `{"client_id":"c","token_endpoint_auth_method":"client_secret_basic"}`, "confidential client"},
		{"no client id", http.StatusCreated, `{"token_endpoint_auth_method":"none"}`, "no client_id"},
		{"redirect dropped", http.StatusCreated, `{"client_id":"c","redirect_uris":["http://127.0.0.1:1/other"]}`, "redirect URI"},
		{"redirect_uris omitted", http.StatusCreated, `{"client_id":"c","token_endpoint_auth_method":"none"}`, "redirect URI"},
		{"redirect_uris empty", http.StatusCreated, `{"client_id":"c","redirect_uris":[]}`, "redirect URI"},
		{"redirect_uris null", http.StatusCreated, `{"client_id":"c","redirect_uris":null}`, "redirect URI"},
		{"refused", http.StatusBadRequest, `{"error":"invalid_redirect_uri"}`, "refused client registration: invalid_redirect_uri"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			manager := NewManager(nil, nil, server.Client(), nil)
			defer func() { _ = manager.Close() }()
			_, err := manager.registerMCPClient(context.Background(), mcpAuthorizationServer{RegistrationEndpoint: server.URL + "/register", Scopes: []string{"default"}}, "http://127.0.0.1:8765/callback")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("registration %s: %v, want %q", tc.body, err, tc.want)
			}
		})
	}
}

func TestBearerChallengeParsing(t *testing.T) {
	fixture, err := mcpauthtest.LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	params, ok := bearerChallengeParams([]string{fixture.WWWAuthenticate})
	if !ok || params["resource_metadata"] != "https://mcp.notion.com/.well-known/oauth-protected-resource/mcp" || params["scope"] != "default" || params["realm"] != "OAuth" {
		t.Fatalf("captured challenge: %v %v", params, ok)
	}
	params, ok = bearerChallengeParams([]string{`Basic realm="x", Bearer error="invalid_token", resource_metadata="https://a.test/m", scope="a b"`})
	if !ok || params["resource_metadata"] != "https://a.test/m" || params["scope"] != "a b" {
		t.Fatalf("second challenge: %v %v", params, ok)
	}
	params, ok = bearerChallengeParams([]string{`Bearer resource_metadata="https://a.test/\"q\"", scope=default`})
	if !ok || params["resource_metadata"] != `https://a.test/"q"` || params["scope"] != "default" {
		t.Fatalf("escaped and token values: %v %v", params, ok)
	}
	if _, ok = bearerChallengeParams([]string{`Basic realm="x"`}); ok {
		t.Fatal("a Basic-only challenge parsed as Bearer")
	}
}

func TestCanonicalResourceAndMetadataURL(t *testing.T) {
	for _, pair := range [][2]string{{"https://MCP.Example.test:443/mcp", "https://mcp.example.test/mcp"}, {"http://127.0.0.1:80", "http://127.0.0.1/"}} {
		left, okLeft := canonicalResource(pair[0])
		right, okRight := canonicalResource(pair[1])
		if !okLeft || !okRight || left != right {
			t.Fatalf("%s and %s should name the same resource: %s %s", pair[0], pair[1], left, right)
		}
	}
	for _, pair := range [][2]string{{"https://mcp.example.test/mcp", "https://mcp.example.test/sse"}, {"https://mcp.example.test/mcp", "http://mcp.example.test/mcp"}, {"https://mcp.example.test/mcp", "https://mcp.example.test:8443/mcp"}} {
		left, _ := canonicalResource(pair[0])
		right, _ := canonicalResource(pair[1])
		if left == right {
			t.Fatalf("%s and %s must not name the same resource", pair[0], pair[1])
		}
	}
	for issuer, want := range map[string]string{
		"https://mcp.example.test":         "https://mcp.example.test/.well-known/oauth-authorization-server",
		"https://mcp.example.test/":        "https://mcp.example.test/.well-known/oauth-authorization-server",
		"https://auth.example.test/tenant": "https://auth.example.test/.well-known/oauth-authorization-server/tenant",
	} {
		parsed, err := url.Parse(issuer)
		if err != nil {
			t.Fatal(err)
		}
		if got := authorizationServerMetadataURL(parsed).String(); got != want {
			t.Fatalf("metadata URL for %s: %s, want %s", issuer, got, want)
		}
	}
}

// TestOnlyTheHostConstructsTheOAuthManager holds the refresh-serialization
// argument: Manager.Refresh serializes refreshes within one process, and only
// the host constructs a Manager, under its exclusive host.lock flock on the
// state directory. A second process therefore cannot refresh, and replay a
// rotated refresh token, concurrently.
func TestOnlyTheHostConstructsTheOAuthManager(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	var constructors []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "node_modules" || strings.HasPrefix(entry.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(body, []byte("auth.NewManager(")) {
			constructors = append(constructors, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(constructors) != 1 || !strings.HasSuffix(constructors[0], "internal/host/host.go") {
		t.Fatalf("OAuth manager constructors outside the host: %v", constructors)
	}
	host, err := os.ReadFile(filepath.Join(root, "internal", "host", "host.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(host, []byte(`"host.lock"`)) || !bytes.Contains(host, []byte("unix.LOCK_EX|unix.LOCK_NB")) {
		t.Fatal("the host no longer takes its exclusive state-directory lock")
	}
}
