// Package mcpauthtest is a deterministic local OAuth 2.1 authorization server
// and protected MCP resource for tests. Its discovery documents are the public
// metadata Notion's hosted MCP server published on the capture date recorded
// in notion-hosted-mcp-metadata.json, with the captured origin rewritten to
// the local fake. It implements the MCP authorization flow the hosted server
// requires: a 401 challenge naming the protected-resource metadata (RFC 9728),
// authorization-server metadata (RFC 8414), dynamic client registration for
// public clients (RFC 7591), PKCE S256, resource indicators (RFC 8707) on
// authorization, code exchange, and refresh, the authorization-response iss
// parameter (RFC 9207), and refresh-token rotation that revokes a grant when a
// rotated-out refresh token is replayed.
package mcpauthtest

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

//go:embed notion-hosted-mcp-metadata.json
var fixtureJSON []byte

// Fixture is the captured public discovery metadata.
type Fixture struct {
	CapturedAt                    string         `json:"captured_at"`
	Source                        string         `json:"source"`
	Scrubbed                      string         `json:"scrubbed"`
	ProtectedResourceMetadataPath string         `json:"protected_resource_metadata_path"`
	WWWAuthenticate               string         `json:"www_authenticate"`
	ProtectedResource             map[string]any `json:"protected_resource"`
	AuthorizationServer           map[string]any `json:"authorization_server"`
}

// CapturedOrigin is the origin the fixture was captured from. The fake
// rewrites it to its own servers.
const CapturedOrigin = "https://mcp.notion.com"

// CapturedResource is the MCP endpoint the captured metadata protects.
const CapturedResource = CapturedOrigin + "/mcp"

// LoadFixture decodes the embedded capture.
func LoadFixture() (Fixture, error) {
	var fixture Fixture
	err := json.Unmarshal(fixtureJSON, &fixture)
	return fixture, err
}

// Request records one HTTP request either fake server received.
type Request struct {
	Host          string
	Method        string
	Path          string
	Authorization string
	Form          url.Values
}

// Options configures a fake.
type Options struct {
	// TLS serves every endpoint over HTTPS with the shared httptest
	// certificate; Client trusts it.
	TLS bool
	// ResourceURL names an existing MCP endpoint, such as an mcptest server,
	// that the caller protects with Gate. When empty the fake serves its own
	// protected resource on a separate host.
	ResourceURL string
}

type client struct {
	redirectURIs []string
	rejected     bool
}

type code struct {
	clientID    string
	redirectURI string
	challenge   string
	resource    string
	used        bool
}

type grant struct {
	clientID string
	current  string
	previous string
	revoked  bool
}

// Fake is the local authorization server plus protected resource.
type Fake struct {
	t           testing.TB
	as          *httptest.Server
	resource    *httptest.Server
	resourceURL string
	fixture     Fixture

	mu sync.Mutex
	// MutateProtectedResource edits the protected-resource document after the
	// origin rewrite.
	MutateProtectedResource func(map[string]any)
	// MutateAuthorizationServer edits the authorization-server document after
	// the origin rewrite.
	MutateAuthorizationServer func(map[string]any)
	// ProtectedResourceBody replaces the protected-resource response body.
	ProtectedResourceBody []byte
	// ProtectedResourceStatus replaces the protected-resource status code.
	ProtectedResourceStatus int
	// Challenge replaces the WWW-Authenticate header; "-" omits it.
	Challenge string
	// ProbeStatus replaces the 401 an unauthenticated MCP request receives.
	ProbeStatus int
	// Identity is merged into every authorization-code token response. It
	// defaults to the user and workspace passed to SetIdentity.
	Identity map[string]any
	// RefreshIdentity is merged into every refresh token response.
	RefreshIdentity map[string]any
	// IssuerParameter controls the iss authorization-response parameter:
	// nil sends the issuer, a pointer to "" omits it, any other value is sent.
	IssuerParameter *string
	// ExpiresIn is the access-token lifetime in seconds.
	ExpiresIn int64

	clients       map[string]*client
	codes         map[string]*code
	access        map[string]string
	refresh       map[string]*grant
	grants        []*grant
	registrations int
	instance      int64
	sequence      int
	requests      []Request
}

// New starts the fake. Every server closes with the test.
func New(t testing.TB, options Options) *Fake {
	t.Helper()
	fixture, err := LoadFixture()
	if err != nil {
		t.Fatalf("mcpauthtest fixture: %v", err)
	}
	fake := &Fake{t: t, instance: instances.Add(1), fixture: fixture, clients: map[string]*client{}, codes: map[string]*code{}, access: map[string]string{}, refresh: map[string]*grant{}, ExpiresIn: 3600}
	start := httptest.NewServer
	if options.TLS {
		start = httptest.NewTLSServer
	}
	fake.as = start(http.HandlerFunc(fake.serveAuthorizationServer))
	t.Cleanup(fake.as.Close)
	fake.resourceURL = options.ResourceURL
	if fake.resourceURL == "" {
		fake.resource = start(http.HandlerFunc(fake.serveResource))
		t.Cleanup(fake.resource.Close)
		fake.resourceURL = fake.resource.URL + "/mcp"
	}
	fake.Identity = map[string]any{"user_id": "user-1", "workspace_id": "ws-1", "bot_id": "bot-1", "workspace_name": "Workspace"}
	return fake
}

// ResourceURL is the protected MCP endpoint.
func (f *Fake) ResourceURL() string { return f.resourceURL }

// Issuer is the authorization server's issuer identifier.
func (f *Fake) Issuer() string { return f.as.URL }

// ProtectedResourceMetadataURL is where the challenge points.
func (f *Fake) ProtectedResourceMetadataURL() string {
	return f.as.URL + f.fixture.ProtectedResourceMetadataPath
}

// Client trusts the fake's certificate and follows no redirects, like a
// browser-less OAuth client.
func (f *Fake) Client() *http.Client { return f.as.Client() }

// Fixture returns the decoded capture.
func (f *Fake) Fixture() Fixture { return f.fixture }

func (f *Fake) rewrite(value any) any {
	switch typed := value.(type) {
	case string:
		if typed == CapturedResource {
			return f.resourceURL
		}
		if strings.HasPrefix(typed, CapturedOrigin) {
			return f.as.URL + strings.TrimPrefix(typed, CapturedOrigin)
		}
		return typed
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = f.rewrite(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = f.rewrite(item)
		}
		return out
	default:
		return typed
	}
}

// ProtectedResourceDocument is the served protected-resource metadata.
func (f *Fake) ProtectedResourceDocument() map[string]any {
	document := f.rewrite(f.fixture.ProtectedResource).(map[string]any)
	if f.MutateProtectedResource != nil {
		f.MutateProtectedResource(document)
	}
	return document
}

// AuthorizationServerDocument is the served authorization-server metadata.
func (f *Fake) AuthorizationServerDocument() map[string]any {
	document := f.rewrite(f.fixture.AuthorizationServer).(map[string]any)
	if f.MutateAuthorizationServer != nil {
		f.MutateAuthorizationServer(document)
	}
	return document
}

// ChallengeHeader is the WWW-Authenticate value the protected resource sends.
func (f *Fake) ChallengeHeader() string {
	if f.Challenge != "" {
		return f.Challenge
	}
	return strings.ReplaceAll(f.fixture.WWWAuthenticate, CapturedOrigin+f.fixture.ProtectedResourceMetadataPath, f.ProtectedResourceMetadataURL())
}

func (f *Fake) record(r *http.Request) {
	entry := Request{Host: r.Host, Method: r.Method, Path: r.URL.Path, Authorization: r.Header.Get("Authorization")}
	if r.Method == http.MethodPost && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		if err := r.ParseForm(); err == nil {
			entry.Form = maps.Clone(r.PostForm)
		}
	}
	if r.Method == http.MethodGet {
		entry.Form = r.URL.Query()
	}
	f.requests = append(f.requests, entry)
}

// Requests returns every request either fake server received, in order.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Registrations counts dynamic client registrations.
func (f *Fake) Registrations() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.registrations
}

// RejectClients makes every registered client unknown to the token endpoint,
// as when a provider deletes a dynamically registered client.
func (f *Fake) RejectClients() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, registered := range f.clients {
		registered.rejected = true
	}
}

// GrantRevoked reports whether any grant was revoked by a rotated-token replay.
func (f *Fake) GrantRevoked() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, current := range f.grants {
		if current.revoked {
			return true
		}
	}
	return false
}

// AccessTokenValid reports whether the protected resource accepts a token.
func (f *Fake) AccessTokenValid(token string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.access[token]
	return ok
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func oauthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// next returns a value unique across every fake in the process, so a test
// running two authorization servers can tell their codes, tokens, and
// clients apart.
func (f *Fake) next(prefix string) string {
	f.sequence++
	return fmt.Sprintf("%s-%d-%d", prefix, f.instance, f.sequence)
}

var instances atomic.Int64

func (f *Fake) serveAuthorizationServer(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == f.fixture.ProtectedResourceMetadataPath:
		if f.ProtectedResourceBody != nil || f.ProtectedResourceStatus != 0 {
			status := f.ProtectedResourceStatus
			if status == 0 {
				status = http.StatusOK
			}
			if status >= 300 && status < 400 {
				w.Header().Set("Location", f.as.URL+"/elsewhere")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(f.ProtectedResourceBody)
			return
		}
		writeJSON(w, http.StatusOK, f.ProtectedResourceDocument())
	case r.Method == http.MethodGet && r.URL.Path == "/.well-known/oauth-authorization-server":
		writeJSON(w, http.StatusOK, f.AuthorizationServerDocument())
	case r.Method == http.MethodPost && r.URL.Path == "/register":
		f.serveRegistration(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/authorize":
		f.serveAuthorize(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/token":
		f.serveToken(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *Fake) serveRegistration(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
	if err != nil || json.Unmarshal(body, &request) != nil || len(request.RedirectURIs) == 0 {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata")
		return
	}
	if request.TokenEndpointAuthMethod != "none" || !slices.Contains(request.GrantTypes, "authorization_code") || !slices.Contains(request.ResponseTypes, "code") {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata")
		return
	}
	for _, redirect := range request.RedirectURIs {
		if _, err := url.Parse(redirect); err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri")
			return
		}
	}
	f.registrations++
	clientID := f.next("mcpauthtest-client")
	f.clients[clientID] = &client{redirectURIs: slices.Clone(request.RedirectURIs)}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  clientID,
		"client_id_issued_at":        1700000000,
		"client_name":                request.ClientName,
		"redirect_uris":              request.RedirectURIs,
		"grant_types":                request.GrantTypes,
		"response_types":             request.ResponseTypes,
		"token_endpoint_auth_method": "none",
	})
}

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// serveAuthorize stands in for the operator's browser consent: a valid request
// redirects straight back with a code, as a signed-in member approving would.
func (f *Fake) serveAuthorize(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	registered, ok := f.clients[query.Get("client_id")]
	if !ok || registered.rejected {
		http.Error(w, "unknown client", http.StatusBadRequest)
		return
	}
	redirect := query.Get("redirect_uri")
	if !slices.Contains(registered.redirectURIs, redirect) {
		http.Error(w, "unregistered redirect", http.StatusBadRequest)
		return
	}
	if query.Get("response_type") != "code" || query.Get("code_challenge_method") != "S256" || query.Get("code_challenge") == "" || query.Get("state") == "" {
		http.Error(w, "invalid authorization request", http.StatusBadRequest)
		return
	}
	if query.Get("resource") != f.resourceURL {
		http.Error(w, "invalid_target: resource indicator is missing or names another resource", http.StatusBadRequest)
		return
	}
	value := f.next("mcpauthtest-code")
	f.codes[value] = &code{clientID: query.Get("client_id"), redirectURI: redirect, challenge: query.Get("code_challenge"), resource: query.Get("resource")}
	target, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "invalid redirect", http.StatusBadRequest)
		return
	}
	values := target.Query()
	values.Set("code", value)
	values.Set("state", query.Get("state"))
	switch {
	case f.IssuerParameter == nil:
		values.Set("iss", f.as.URL)
	case *f.IssuerParameter != "":
		values.Set("iss", *f.IssuerParameter)
	}
	target.RawQuery = values.Encode()
	w.Header().Set("Location", target.String())
	w.WriteHeader(http.StatusFound)
}

func (f *Fake) issue(clientID string, current *grant, identity map[string]any) map[string]any {
	accessToken := f.next("mcpauthtest-access-secret")
	refreshToken := f.next("mcpauthtest-refresh-secret")
	f.access[accessToken] = clientID
	if current.current != "" {
		current.previous = current.current
	}
	current.current = refreshToken
	f.refresh[refreshToken] = current
	response := map[string]any{"access_token": accessToken, "refresh_token": refreshToken, "token_type": "bearer", "expires_in": f.ExpiresIn, "scope": "default"}
	for key, value := range identity {
		response[key] = value
	}
	return response
}

func (f *Fake) serveToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	form := r.PostForm
	if form.Get("client_secret") != "" || r.Header.Get("Authorization") != "" {
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	registered, ok := f.clients[form.Get("client_id")]
	if !ok || registered.rejected {
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	if form.Get("resource") != f.resourceURL {
		oauthError(w, http.StatusBadRequest, "invalid_target")
		return
	}
	switch form.Get("grant_type") {
	case "authorization_code":
		issued, ok := f.codes[form.Get("code")]
		if !ok || issued.used || issued.clientID != form.Get("client_id") || issued.redirectURI != form.Get("redirect_uri") || issued.resource != form.Get("resource") {
			oauthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		issued.used = true
		if s256(form.Get("code_verifier")) != issued.challenge {
			oauthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		current := &grant{clientID: issued.clientID}
		f.grants = append(f.grants, current)
		writeJSON(w, http.StatusOK, f.issue(issued.clientID, current, f.Identity))
	case "refresh_token":
		token := form.Get("refresh_token")
		current, ok := f.refresh[token]
		if !ok || current.revoked || current.clientID != form.Get("client_id") {
			oauthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		if token != current.current {
			// Replaying a rotated-out refresh token revokes the whole grant.
			current.revoked = true
			for accessToken, owner := range f.access {
				if owner == current.clientID {
					delete(f.access, accessToken)
				}
			}
			oauthError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
		writeJSON(w, http.StatusOK, f.issue(current.clientID, current, f.RefreshIdentity))
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
	}
}

// Gate enforces bearer authorization for a protected MCP endpoint. It returns
// true when it wrote a 401 challenge, so it fits mcptest.Server.Intercept.
func (f *Fake) Gate(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(r)
	header := r.Header.Get("Authorization")
	token, bearer := strings.CutPrefix(header, "Bearer ")
	if !bearer {
		token, bearer = strings.CutPrefix(header, "bearer ")
	}
	if bearer {
		if _, ok := f.access[token]; ok {
			return false
		}
	}
	if challenge := f.ChallengeHeader(); challenge != "-" {
		w.Header().Set("WWW-Authenticate", challenge)
	}
	status := http.StatusUnauthorized
	if f.ProbeStatus != 0 {
		status = f.ProbeStatus
	}
	w.WriteHeader(status)
	return true
}

func (f *Fake) serveResource(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	if f.Gate(w, r, nil) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{}})
}

// Authorize plays the operator's browser: it opens the authorization URL at
// the fake, approves, and returns the redirect the browser would land on.
func (f *Fake) Authorize(authorizationURL string) (*url.URL, error) {
	browser := *f.Client()
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := browser.Get(authorizationURL)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	if response.StatusCode != http.StatusFound {
		return nil, fmt.Errorf("authorization refused: %d %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	return url.Parse(response.Header.Get("Location"))
}

// IssuedSecrets lists every authorization code, access token, and refresh
// token the fake issued, for leak assertions.
func (f *Fake) IssuedSecrets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	secrets := make([]string, 0, len(f.codes)+len(f.access)+len(f.refresh))
	for value := range f.codes {
		secrets = append(secrets, value)
	}
	for value := range f.access {
		secrets = append(secrets, value)
	}
	for value := range f.refresh {
		secrets = append(secrets, value)
	}
	return secrets
}
