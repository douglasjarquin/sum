package auth

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type Manager struct {
	mu         sync.Mutex
	store      *store.Store
	custody    Custody
	client     *http.Client
	now        func() time.Time
	loopback   map[string]*loopbackCallback
	loopbackMu sync.Mutex
	closed     bool
	closeOnce  sync.Once
	// held keeps, in memory only, the credential an unbound hosted MCP
	// connection's authorization returned until the operator confirms or
	// declines the identity that came with it. Nothing reaches custody or the
	// store before confirmation, and a host restart drops it.
	held   map[string]heldIdentity
	heldMu sync.Mutex
}

type heldIdentity struct {
	connectionID string
	attempt      store.OAuthAttempt
	credential   Credential
	identity     store.ConnectionIdentity
	expiresAt    time.Time
}

// identityConfirmationWindow bounds how long a returned identity waits for the
// operator's answer.
const identityConfirmationWindow = 5 * time.Minute

// Identity confirmation modes an authorization completion carries for a
// hosted MCP connection registered without its member and workspace.
const (
	// IdentityConfirmPrompt holds the returned identity for the operator to
	// confirm or decline with ConfirmIdentity.
	IdentityConfirmPrompt = "prompt"
	// IdentityConfirmAccept binds the returned identity at once; the operator
	// accepted it in advance for non-interactive use.
	IdentityConfirmAccept = "accept"
)

// ErrIdentityConfirmationRequired refuses a completion for an unbound hosted
// MCP connection that carries no confirmation mode. The attempt is not
// consumed, so the operator can complete it again with one.
var ErrIdentityConfirmationRequired = errors.New("this connection does not name its member and workspace yet, so the identity this sign-in returns must be confirmed: complete it with sum connections oauth complete on a terminal to confirm it at the prompt, or pass --accept-identity; the authorization attempt is still usable")

type loopbackCallback struct {
	server   *http.Server
	listener net.Listener
}

type FlowInput struct {
	Config       store.OAuthConfig
	ClientSecret string
	RelaySecret  string
	TTL          time.Duration
	// RegisterClient explicitly replaces a hosted MCP connection's registered
	// OAuth client with a new dynamic registration.
	RegisterClient bool
}

// Client registration outcomes a hosted MCP authorization start reports.
const (
	ClientRegistered = "registered"
	ClientReused     = "reused"
)

type StartResult struct {
	AttemptID        string `json:"attempt_id"`
	AuthorizationURL string `json:"authorization_url"`
	ExpiresAt        int64  `json:"expires_at"`
	// ClientRegistration is "registered" or "reused" for a hosted MCP
	// connection and empty for operator-configured OAuth.
	ClientRegistration string `json:"client_registration,omitempty"`
}

type CallbackInput struct {
	ConnectionID string
	AttemptID    string
	State        string
	Code         string
	// Issuer is the authorization response's iss parameter (RFC 9207), when
	// the redirect carried one.
	Issuer         string
	RelayTime      int64
	RelaySignature string
	// IdentityConfirmation is IdentityConfirmPrompt or IdentityConfirmAccept
	// for an unbound hosted MCP connection, and ignored otherwise.
	IdentityConfirmation string
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	// UserID and WorkspaceID are the identity members a hosted MCP server's
	// token response carries; Notion's hosted MCP server documents both. An
	// id that is absent, an empty string, or JSON null decodes empty and is
	// treated as not returned. WorkspaceName, when present, helps the
	// operator recognize the workspace.
	UserID        string `json:"user_id"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name"`
	Error         string `json:"error"`
}

func NewManager(store *store.Store, custody Custody, client *http.Client, now func() time.Time) *Manager {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	bounded := *client
	bounded.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	client = &bounded
	if now == nil {
		now = time.Now
	}
	return &Manager{store: store, custody: custody, client: client, now: now, loopback: make(map[string]*loopbackCallback), held: make(map[string]heldIdentity)}
}

func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	var err error
	m.closeOnce.Do(func() {
		m.loopbackMu.Lock()
		m.closed = true
		callbacks := make([]*loopbackCallback, 0, len(m.loopback))
		for _, callback := range m.loopback {
			callbacks = append(callbacks, callback)
		}
		m.loopback = make(map[string]*loopbackCallback)
		m.loopbackMu.Unlock()
		for _, callback := range callbacks {
			err = errors.Join(err, callback.server.Close())
			_ = callback.listener.Close()
		}
		m.heldMu.Lock()
		m.held = make(map[string]heldIdentity)
		m.heldMu.Unlock()
	})
	return err
}

// dropHeldIdentities discards every held identity for the connection, or the
// expired ones when connectionID is empty.
func (m *Manager) dropHeldIdentities(connectionID string) {
	now := m.now()
	m.heldMu.Lock()
	for attemptID, held := range m.held {
		if (connectionID != "" && held.connectionID == connectionID) || (connectionID == "" && !now.Before(held.expiresAt)) {
			delete(m.held, attemptID)
		}
	}
	m.heldMu.Unlock()
}

func (m *Manager) closeLoopbackAttempt(attemptID string) {
	m.loopbackMu.Lock()
	callback, ok := m.loopback[attemptID]
	if ok {
		delete(m.loopback, attemptID)
	}
	m.loopbackMu.Unlock()
	if !ok {
		return
	}
	_ = callback.server.Close()
	_ = callback.listener.Close()
}

// retireLoopbackAttempt frees a consumed attempt's loopback redirect port at
// once: it closes the listener synchronously and lets any in-flight callback
// response finish. A hosted MCP client is registered for one redirect URI, so
// re-authorization must be able to bind the same port right away.
func (m *Manager) retireLoopbackAttempt(attemptID string) {
	m.loopbackMu.Lock()
	callback, ok := m.loopback[attemptID]
	if ok {
		delete(m.loopback, attemptID)
	}
	m.loopbackMu.Unlock()
	if !ok {
		return
	}
	_ = callback.listener.Close()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = callback.server.Shutdown(ctx)
		cancel()
	}()
}

func (m *Manager) discardAttemptArtifacts(ctx context.Context, attempts []store.OAuthAttempt) error {
	var err error
	for _, attempt := range attempts {
		m.closeLoopbackAttempt(attempt.AttemptID)
		err = errors.Join(err, m.custody.Delete(ctx, verifierKey(attempt.AttemptID)), m.custody.Delete(ctx, attemptClientSecretKey(attempt.AttemptID)))
	}
	return err
}

func (m *Manager) SweepExpiredAttempts(ctx context.Context) error {
	m.dropHeldIdentities("")
	expired, err := m.store.ExpireOAuthAttempts(ctx, m.now().UnixMilli())
	if err != nil {
		return err
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err = errors.Join(err, m.discardAttemptArtifacts(cleanupCtx, expired))
	cancel()
	return err
}

// identityEndpointFor names the HTTP identity endpoint operator-configured
// OAuth verifies a new credential against. Hosted MCP connections have none:
// their identity comes from the token response, and their access token goes
// only to the MCP resource.
func identityEndpointFor(provider, serverURL, configured string) string {
	if store.HostedMCPProvider(provider) {
		return ""
	}
	if configured != "" {
		return configured
	}
	parsed, err := url.Parse(serverURL)
	if err != nil || parsed.Host == "" {
		return ""
	}
	switch provider {
	case "github":
		parsed.Path = strings.TrimSuffix(parsed.Path, "/") + "/user"
	default:
		parsed.Path = strings.TrimSuffix(parsed.Path, "/") + "/oauth2/v3/userinfo"
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

func CredentialKey(connectionID, accountEpoch string) string {
	return "connection/" + connectionID + "/" + accountEpoch
}
func verifierKey(attemptID string) string { return "oauth-verifier/" + attemptID }

// attemptClientSecretKey holds an operator-supplied client secret for one
// attempt. It moves to the epoch's clientSecretKey only when that attempt's
// credential is activated, so an unfinished start never changes the secret
// the live credential refreshes with.
func attemptClientSecretKey(attemptID string) string {
	return "oauth-attempt-client-secret/" + attemptID
}
func clientSecretKey(connectionID, epoch string) string {
	return "oauth-client-secret/" + connectionID + "/" + epoch
}
func relaySecretKey(connectionID, epoch string) string {
	return "oauth-relay-secret/" + connectionID + "/" + epoch
}

func randomURLSafe(bytes int) (string, error) {
	body := make([]byte, bytes)
	if _, err := io.ReadFull(rand.Reader, body); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(body), nil
}

func validEndpoint(endpoint string, loopback bool) bool {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	host := parsed.Hostname()
	isLoopback := host == "localhost" || net.ParseIP(host).IsLoopback()
	if parsed.Scheme == "https" {
		return true
	}
	return parsed.Scheme == "http" && (loopback || isLoopback)
}

func validRedirect(mode, redirect string) bool {
	parsed, err := url.Parse(redirect)
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Port() == "0" {
		return false
	}
	host := parsed.Hostname()
	loopback := host == "localhost" || net.ParseIP(host).IsLoopback()
	if mode == "loopback" {
		return parsed.Scheme == "http" && loopback
	}
	return parsed.Scheme == "https" || loopback
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

func (m *Manager) startLoopbackCallback(connectionID, attemptID, redirectURI string, expiresAt int64) (*loopbackCallback, error) {
	parsed, err := url.Parse(redirectURI)
	if err != nil {
		return nil, errors.New("oauth redirect URI is invalid")
	}
	port := parsed.Port()
	if port == "" {
		port = defaultPort(parsed.Scheme)
	}
	m.loopbackMu.Lock()
	if m.closed {
		m.loopbackMu.Unlock()
		return nil, errors.New("oauth manager is closed")
	}
	m.loopbackMu.Unlock()
	listener, err := net.Listen("tcp", net.JoinHostPort(parsed.Hostname(), port))
	if err != nil {
		return nil, errors.New("oauth loopback redirect port is unavailable")
	}
	callback := &loopbackCallback{listener: listener}
	callbackPath := parsed.Path
	if callbackPath == "" {
		callbackPath = "/"
	}
	mux := http.NewServeMux()
	mux.HandleFunc(callbackPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != callbackPath {
			http.NotFound(w, r)
			return
		}
		query := r.URL.Query()
		states := query["state"]
		codes := query["code"]
		if len(states) != 1 || len(codes) != 1 || states[0] == "" || codes[0] == "" {
			http.Error(w, "OAuth callback was incomplete; return to Sum and restart authorization.", http.StatusBadRequest)
			return
		}
		issuers := query["iss"]
		if len(issuers) > 1 {
			http.Error(w, "OAuth callback was incomplete; return to Sum and restart authorization.", http.StatusBadRequest)
			return
		}
		issuer := ""
		if len(issuers) == 1 {
			issuer = issuers[0]
		}
		state, code := states[0], codes[0]
		callbackCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, err := m.CompleteAuth(callbackCtx, CallbackInput{ConnectionID: connectionID, AttemptID: attemptID, State: state, Code: code, Issuer: issuer})
		cancel()
		if errors.Is(err, ErrIdentityConfirmationRequired) {
			// The browser cannot confirm the returned identity, so this
			// attempt stays unconsumed for the operator's terminal.
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = fmt.Fprintf(w, "Sum needs you to confirm which member and workspace this connection is for.\nCopy this page's full address from the browser's address bar, return to your terminal, run\n\n  sum connections oauth complete %s --attempt-id %s --redirect-url-stdin\n\nand paste the address at its prompt.\n", connectionID, attemptID)
			return
		}
		if err != nil {
			http.Error(w, "OAuth authorization could not be completed; return to Sum for the exact error.", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("Sum connection authorization is complete. You may close this browser tab.\n"))
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = callback.server.Shutdown(ctx)
			cancel()
		}()
	})
	callback.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	m.loopbackMu.Lock()
	if m.closed {
		m.loopbackMu.Unlock()
		_ = listener.Close()
		return nil, errors.New("oauth manager is closed")
	}
	m.loopback[attemptID] = callback
	m.loopbackMu.Unlock()
	go func() {
		serveErr := callback.server.Serve(listener)
		m.loopbackMu.Lock()
		if m.loopback[attemptID] == callback {
			delete(m.loopback, attemptID)
		}
		m.loopbackMu.Unlock()
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			_ = listener.Close()
		}
	}()
	if lifetime := time.UnixMilli(expiresAt).Sub(m.now()); lifetime > 0 {
		time.AfterFunc(lifetime, func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = callback.server.Shutdown(ctx)
			cancel()
		})
	}
	return callback, nil
}

// StartAuth begins an authorization attempt. It never changes the OAuth config
// the connection's current credential refreshes against: the attempt row
// carries the client and endpoints this authorization uses, and a completed
// authorization promotes them when it activates its credential.
func (m *Manager) StartAuth(ctx context.Context, input FlowInput) (StartResult, error) {
	var result StartResult
	if m == nil || m.store == nil || m.custody == nil {
		return result, errors.New("oauth manager is not configured")
	}
	unlock := m.store.LockConnection(input.Config.ConnectionID)
	defer unlock()
	connection, err := m.store.InspectConnection(ctx, input.Config.ConnectionID)
	if err != nil {
		return result, err
	}
	if connection.AccountEpoch != input.Config.AccountEpoch || connection.Provider != input.Config.Provider {
		return result, errors.New("oauth config does not match the current connection identity")
	}
	// An unavailable connection can be authorized again: its new credential
	// replaces the one custody could not read.
	if connection.Status == store.ConnectionRemoved || connection.Status == store.ConnectionLocked {
		return result, errors.New("connection cannot start OAuth in its current state")
	}
	if input.TTL <= 0 {
		input.TTL = 10 * time.Minute
	}
	if input.TTL > 30*time.Minute {
		return result, errors.New("oauth attempt TTL is too long")
	}
	if !validRedirect(input.Config.Mode, input.Config.RedirectURI) {
		return result, errors.New("oauth redirect URI is not valid for the selected mode")
	}
	if input.Config.Mode == "relay" && input.RelaySecret == "" {
		return result, errors.New("relay mode requires a configured relay secret")
	}
	if !store.HostedMCPProvider(connection.Provider) && input.RegisterClient {
		return result, errors.New("client registration applies only to hosted MCP connections")
	}
	now := m.now().UnixMilli()
	m.dropHeldIdentities(connection.ConnectionID)
	superseded, err := m.store.InvalidatePendingOAuthAttempts(ctx, connection.ConnectionID)
	if err != nil {
		return result, err
	}
	cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	if err = m.discardAttemptArtifacts(cleanupCtx, superseded); err != nil {
		cleanupCancel()
		return result, errors.New("superseded oauth attempt cleanup failed")
	}
	cleanupCancel()
	state, err := randomURLSafe(32)
	if err != nil {
		return result, err
	}
	verifier, err := randomURLSafe(32)
	if err != nil {
		return result, err
	}
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])
	attemptID := "oa_" + uuid.NewV7().String()
	expires := now + input.TTL.Milliseconds()
	// Bind the loopback redirect before discovery, so a busy port fails the
	// start before a new client is registered for that redirect.
	var callback *loopbackCallback
	if input.Config.Mode == "loopback" {
		callback, err = m.startLoopbackCallback(connection.ConnectionID, attemptID, input.Config.RedirectURI, expires)
		if err != nil {
			return result, err
		}
	}
	discardArtifacts := func() {
		if callback != nil {
			m.closeLoopbackAttempt(attemptID)
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = m.custody.Delete(cleanupCtx, verifierKey(attemptID))
		_ = m.custody.Delete(cleanupCtx, attemptClientSecretKey(attemptID))
		cancel()
	}
	if store.HostedMCPProvider(connection.Provider) {
		var registration string
		input.Config, registration, err = m.prepareHostedMCPConfig(ctx, connection, input)
		if err != nil {
			discardArtifacts()
			return result, err
		}
		result.ClientRegistration = registration
	} else {
		identityEndpoint := identityEndpointFor(connection.Provider, connection.ServerURL, input.Config.IdentityEndpoint)
		if identityEndpoint == "" || !validEndpoint(input.Config.AuthEndpoint, false) || !validEndpoint(input.Config.TokenEndpoint, false) || !validEndpoint(identityEndpoint, false) {
			discardArtifacts()
			return result, errors.New("oauth endpoints or redirect URI are not valid for the selected mode")
		}
		input.Config.IdentityEndpoint = identityEndpoint
	}
	if input.ClientSecret != "" {
		if err = m.custody.Put(ctx, attemptClientSecretKey(attemptID), Credential{AccessToken: input.ClientSecret}); err != nil {
			discardArtifacts()
			return result, errors.New("client secret custody write failed")
		}
	}
	// The relay secret authenticates completions of this connection's
	// attempts only; the start above already superseded every earlier one.
	if input.RelaySecret != "" {
		if err = m.custody.Put(ctx, relaySecretKey(connection.ConnectionID, connection.AccountEpoch), Credential{AccessToken: input.RelaySecret}); err != nil {
			discardArtifacts()
			return result, errors.New("relay secret custody write failed")
		}
	} else {
		_ = m.custody.Delete(ctx, relaySecretKey(connection.ConnectionID, connection.AccountEpoch))
	}
	if err = m.custody.Put(ctx, verifierKey(attemptID), Credential{AccessToken: verifier}); err != nil {
		discardArtifacts()
		return result, errors.New("PKCE verifier custody write failed")
	}
	stateSum := sha256.Sum256([]byte(state))
	attempt := store.OAuthAttempt{AttemptID: attemptID, ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, Provider: connection.Provider, Mode: input.Config.Mode, ClientID: input.Config.ClientID, AuthEndpoint: input.Config.AuthEndpoint, TokenEndpoint: input.Config.TokenEndpoint, IdentityEndpoint: input.Config.IdentityEndpoint, RedirectURI: input.Config.RedirectURI, Scopes: append([]string{}, input.Config.Scopes...), CodeChallenge: challenge, Issuer: input.Config.Issuer, Resource: input.Config.Resource, IssuerParameterRequired: input.Config.IssuerParameterRequired, ExpiresAt: expires}
	if err = m.store.CreateOAuthAttempt(ctx, attempt, hex.EncodeToString(stateSum[:]), now); err != nil {
		discardArtifacts()
		return result, err
	}
	authURL, err := url.Parse(input.Config.AuthEndpoint)
	if err != nil {
		return result, errors.New("oauth authorization endpoint is invalid")
	}
	query := authURL.Query()
	query.Set("response_type", "code")
	query.Set("client_id", input.Config.ClientID)
	query.Set("redirect_uri", input.Config.RedirectURI)
	query.Set("state", state)
	if len(input.Config.Scopes) > 0 {
		query.Set("scope", strings.Join(input.Config.Scopes, " "))
	}
	query.Set("code_challenge", challenge)
	query.Set("code_challenge_method", "S256")
	if input.Config.Resource != "" {
		query.Set("resource", input.Config.Resource)
	}
	authURL.RawQuery = query.Encode()
	result.AttemptID = attemptID
	result.AuthorizationURL = authURL.String()
	result.ExpiresAt = expires
	return result, nil
}

// registeredMCPClient is the public client most recently registered for the
// connection's account epoch: the newest hosted attempt's client, which may be
// a registration whose authorization was never completed, else the client the
// current credential was issued to.
func (m *Manager) registeredMCPClient(ctx context.Context, connection store.Connection) (store.OAuthConfig, bool, error) {
	attempts, err := m.store.ListOAuthAttempts(ctx, connection.ConnectionID, connection.AccountEpoch)
	if err != nil {
		return store.OAuthConfig{}, false, err
	}
	for index := len(attempts) - 1; index >= 0; index-- {
		if attempt := attempts[index]; attempt.ClientID != "" && attempt.Issuer != "" {
			return store.OAuthConfigFromAttempt(attempt, false), true, nil
		}
	}
	existing, err := m.store.LoadOAuthConfig(ctx, connection.ConnectionID)
	if err == nil && existing.AccountEpoch == connection.AccountEpoch && existing.ClientID != "" && existing.Issuer != "" {
		return existing, true, nil
	}
	return store.OAuthConfig{}, false, nil
}

// prepareHostedMCPConfig discovers the hosted MCP server's authorization
// server and picks the dynamically registered public client this attempt
// uses. The client registered for the connection's current account epoch is
// reused; it is replaced only when the operator explicitly asks for a new
// registration, never silently. A new registration is recorded only on the
// attempt it starts: the live credential keeps refreshing with its own client
// until an authorization with the new one completes. Operator-supplied
// endpoints, client credentials, scopes, and identity endpoints are refused
// because the server publishes its own.
func (m *Manager) prepareHostedMCPConfig(ctx context.Context, connection store.Connection, input FlowInput) (store.OAuthConfig, string, error) {
	requested := input.Config
	if requested.ClientID != "" || requested.AuthEndpoint != "" || requested.TokenEndpoint != "" || requested.IdentityEndpoint != "" || len(requested.Scopes) != 0 || input.ClientSecret != "" {
		return store.OAuthConfig{}, "", errors.New("hosted MCP connections discover their authorization server and register their own OAuth client; omit the client id, client secret, endpoints, identity endpoint, and scopes")
	}
	server, err := m.discoverMCPAuthorization(ctx, connection.ServerURL)
	if err != nil {
		return store.OAuthConfig{}, "", err
	}
	config := store.OAuthConfig{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, Provider: connection.Provider, AuthEndpoint: server.AuthorizationEndpoint, TokenEndpoint: server.TokenEndpoint, RedirectURI: requested.RedirectURI, Scopes: append([]string{}, server.Scopes...), Mode: requested.Mode, Issuer: server.Issuer, Resource: server.Resource, IssuerParameterRequired: server.IssuerParameterRequired}
	registered, found, err := m.registeredMCPClient(ctx, connection)
	if err != nil {
		return store.OAuthConfig{}, "", err
	}
	if found && !input.RegisterClient {
		if registered.Issuer != server.Issuer || registered.Resource != server.Resource {
			return store.OAuthConfig{}, "", errors.New("the hosted MCP server's authorization server changed since its OAuth client was registered; rerun oauth start with --register-client to register a new client")
		}
		if registered.RedirectURI != requested.RedirectURI {
			return store.OAuthConfig{}, "", fmt.Errorf("the registered OAuth client allows only the redirect URI %s; start with that --redirect-uri, or rerun with --register-client to register a new client", registered.RedirectURI)
		}
		config.ClientID = registered.ClientID
		return config, ClientReused, nil
	}
	clientID, err := m.registerMCPClient(ctx, server, requested.RedirectURI)
	if err != nil {
		return store.OAuthConfig{}, "", err
	}
	config.ClientID = clientID
	return config, ClientRegistered, nil
}

func (m *Manager) relayValid(ctx context.Context, config store.OAuthAttempt, input CallbackInput, now int64) bool {
	if config.Mode == "loopback" {
		return input.RelaySignature == "" && input.RelayTime == 0
	}
	if input.RelayTime == 0 || input.RelaySignature == "" || input.RelayTime < now-5*60*1000 || input.RelayTime > now+60*1000 {
		return false
	}
	secretRecord, err := m.custody.Get(ctx, relaySecretKey(config.ConnectionID, config.AccountEpoch))
	if err != nil || secretRecord.Credential.AccessToken == "" {
		return false
	}
	message := input.AttemptID + "\n" + input.State + "\n" + input.ConnectionID + "\n" + input.Code + "\n" + strconv.FormatInt(input.RelayTime, 10)
	sum := hmac.New(sha256.New, []byte(secretRecord.Credential.AccessToken))
	_, _ = sum.Write([]byte(message))
	expected := hex.EncodeToString(sum.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(input.RelaySignature))
}

// tokenRequest posts one token request. On failure it returns the OAuth
// error code the endpoint sent, if any, so callers can tell a dead grant
// (invalid_grant) or an unknown client (invalid_client) from other failures.
func (m *Manager) tokenRequest(ctx context.Context, endpoint string, values url.Values) (tokenResponse, string, error) {
	var token tokenResponse
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return token, "", errors.New("oauth token endpoint is invalid")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	response, err := m.client.Do(request)
	if err != nil {
		return token, "", errors.New("oauth token endpoint request failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	if err != nil {
		return token, "", errors.New("oauth token response could not be read")
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		errorCode := ""
		if len(body) > 0 {
			var failure struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &failure) == nil {
				errorCode = failure.Error
			}
		}
		return token, errorCode, fmt.Errorf("oauth token endpoint rejected the request with status %d", response.StatusCode)
	}
	if err = json.Unmarshal(body, &token); err != nil || token.AccessToken == "" {
		return token, "", errors.New("oauth token response was not a valid token document")
	}
	if token.TokenType == "" || strings.EqualFold(token.TokenType, "bearer") {
		token.TokenType = "Bearer"
	}
	return token, "", nil
}

// transmission is the transport's own account of whether a request may have
// reached its server. net/http writes no byte of a request until it has a
// connection for it, and reports both steps through httptrace: GetConn before
// it creates or retrieves one, GotConn once it has one, before it writes, for
// HTTP/1 and HTTP/2 alike. WroteHeaderField and WroteHeaders come too late:
// they fire after bytes reach a buffer that may already have flushed.
type transmission struct {
	gettingConn atomic.Bool
	gotConn     atomic.Bool
}

// trace returns ctx carrying a trace that fills in t.
func (t *transmission) trace(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { t.gettingConn.Store(true) },
		GotConn: func(httptrace.GotConnInfo) { t.gotConn.Store(true) },
	})
}

// mayHaveSent is false only when the transport shows that no byte of the
// request was written: it began obtaining a connection and never got one. A
// transport that reports neither step, or a request that failed before the
// transport began, may have sent it.
func (t *transmission) mayHaveSent() bool {
	return !t.gettingConn.Load() || t.gotConn.Load()
}

func identityText(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
	}
	return ""
}

func identityPathValues(document any, paths ...string) []string {
	values := make([]string, 0)
	for _, path := range paths {
		current := document
		for _, part := range strings.Split(path, ".") {
			object, ok := current.(map[string]any)
			if !ok {
				current = nil
				break
			}
			current = object[part]
		}
		if text := identityText(current); text != "" {
			values = append(values, text)
		}
	}
	return values
}

// accountIdentityPaths names the identity document fields that together name
// a provider account; a connection's account ID is one of them.
func accountIdentityPaths(provider string) []string {
	switch provider {
	case "google":
		return []string{"sub", "email"}
	case "github":
		return []string{"id", "login"}
	default:
		return nil
	}
}

func accountIdentityValues(provider string, document any) []string {
	paths := accountIdentityPaths(provider)
	if paths == nil {
		return nil
	}
	return identityPathValues(document, paths...)
}

func identityMatch(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// errIdentityMismatch reports that the identity endpoint named another account
// than the connection's: it returned every field that names an account, and
// none is the connection's account ID. It is definite evidence about the
// credential, unlike every other identity verification failure, which only
// leaves it unverified.
var errIdentityMismatch = errors.New("oauth identity verification failed: browser account does not match the connection account")

// errIdentityInconclusive reports a successful identity response that does not
// name a whole account: an empty, partial, or unrecognized document is no
// evidence of another account.
var errIdentityInconclusive = errors.New("oauth identity verification response did not name the whole account identity")

// errIdentityTokenRejected reports that the identity endpoint refused the
// access token itself (401 or 403), which says the token is unusable, not
// which account it belongs to.
var errIdentityTokenRejected = errors.New("oauth identity verification endpoint rejected the access token")

func (m *Manager) verifyIdentity(ctx context.Context, connection store.Connection, attempt store.OAuthAttempt, token tokenResponse) error {
	if attempt.IdentityEndpoint == "" {
		return errors.New("oauth identity verification endpoint is unavailable")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, attempt.IdentityEndpoint, nil)
	if err != nil {
		return errors.New("oauth identity verification endpoint is invalid")
	}
	request.Header.Set("Accept", "application/json")
	tokenType := token.TokenType
	if tokenType == "" {
		tokenType = "Bearer"
	}
	request.Header.Set("Authorization", tokenType+" "+token.AccessToken)
	response, err := m.client.Do(request)
	if err != nil {
		return errors.New("oauth identity verification request failed")
	}
	defer response.Body.Close()
	// The status alone decides a refusal and every other non-2xx answer, so
	// a body that is too large or fails mid-read cannot turn a refusal into
	// an inconclusive answer.
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return errIdentityTokenRejected
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return errors.New("oauth identity verification endpoint rejected the credential")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 64*1024+1))
	if err != nil || len(body) > 64*1024 {
		return errors.New("oauth identity verification response could not be read")
	}
	var document any
	if err = json.Unmarshal(body, &document); err != nil {
		return errors.New("oauth identity verification response was not valid JSON")
	}
	paths := accountIdentityPaths(connection.Provider)
	values := identityPathValues(document, paths...)
	switch {
	case identityMatch(values, connection.AccountID):
		return nil
	case len(paths) == 0 || len(values) < len(paths):
		return errIdentityInconclusive
	default:
		return errIdentityMismatch
	}
}

func (m *Manager) setConnectionStatus(ctx context.Context, connectionID, status, reason string) {
	unlock := m.store.LockConnection(connectionID)
	_, _ = m.store.SetConnectionStatus(ctx, connectionID, status, reason, m.now().UnixMilli())
	unlock()
}

var errConnectionIdentityChanged = errors.New("connection identity changed")

type credentialSnapshot struct {
	record Record
	exists bool
}

func snapshotCredential(ctx context.Context, custody Custody, key string) credentialSnapshot {
	record, err := custody.Get(ctx, key)
	if err != nil {
		return credentialSnapshot{}
	}
	return credentialSnapshot{record: record, exists: true}
}

func activatableConnectionStatus(status string) bool {
	switch status {
	case store.ConnectionActive, store.ConnectionExpired, store.ConnectionReauthRequired, store.ConnectionUnavailable:
		return true
	default:
		return false
	}
}

func restoreCredentialSnapshot(ctx context.Context, custody Custody, key string, snapshot credentialSnapshot) error {
	if !snapshot.exists {
		return custody.Delete(ctx, key)
	}
	state := snapshot.record.State
	if state == "" {
		state = StateReady
	}
	// One write, so a restored credential is never readable in another state.
	return custody.PutState(ctx, key, snapshot.record.Credential, state)
}

func (m *Manager) settleFailedActivation(ctx context.Context, connectionID, accountEpoch, credentialKey string, snapshot credentialSnapshot) error {
	connection, err := m.store.InspectConnection(ctx, connectionID)
	if err == nil && (connection.AccountEpoch != accountEpoch || connection.Status == store.ConnectionRemoved) {
		return m.custody.Delete(ctx, credentialKey)
	}
	return restoreCredentialSnapshot(ctx, m.custody, credentialKey, snapshot)
}

// activateAuthorization stores the credential a completed attempt produced
// and activates the connection. The same store transaction promotes the
// attempt's client and endpoints into the connection's OAuth config, so
// refreshes use what this credential was issued under, and a non-nil bind
// binds an unbound hosted MCP connection to the confirmed identity. The
// attempt's operator-supplied client secret, if any, becomes the epoch's
// with it. On failure the previous credential and secret are restored.
func (m *Manager) activateAuthorization(ctx context.Context, attempt store.OAuthAttempt, credential Credential, clientSecret string, bind *store.ConnectionIdentity) error {
	connectionID, accountEpoch := attempt.ConnectionID, attempt.AccountEpoch
	credentialKey := CredentialKey(connectionID, accountEpoch)
	secretKey := clientSecretKey(connectionID, accountEpoch)
	unlock := m.store.LockConnection(connectionID)
	defer unlock()
	connection, err := m.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return err
	}
	if connection.AccountEpoch != accountEpoch {
		return fmt.Errorf("%w before oauth credential activation", errConnectionIdentityChanged)
	}
	if connection.Status == store.ConnectionRemoved {
		return errors.New("connection was removed before oauth credential activation")
	}
	if !activatableConnectionStatus(connection.Status) {
		return fmt.Errorf("connection cannot activate oauth credentials while status is %s", connection.Status)
	}
	if bind != nil && !store.ConnectionUnbound(connection) {
		return errors.New("connection identity was bound or replaced before the returned identity was confirmed")
	}
	hasSecret := clientSecret != ""
	authorized := store.OAuthConfigFromAttempt(attempt, hasSecret)
	credential.IssuedUnder = issuedUnder(authorized)
	credentialSnapshot := snapshotCredential(ctx, m.custody, credentialKey)
	secretSnapshot := snapshotCredential(ctx, m.custody, secretKey)
	restore := func(cause error) error {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cleanupCancel()
		cleanupErr := errors.Join(m.settleFailedActivation(cleanupCtx, connectionID, accountEpoch, credentialKey, credentialSnapshot), restoreCredentialSnapshot(cleanupCtx, m.custody, secretKey, secretSnapshot))
		if cleanupErr != nil {
			return errors.Join(cause, errors.New("oauth credential custody settlement failed"))
		}
		return cause
	}
	if err = m.custody.Put(ctx, credentialKey, credential); err != nil {
		return restore(errors.New("oauth credential custody write failed"))
	}
	if hasSecret {
		err = m.custody.Put(ctx, secretKey, Credential{AccessToken: clientSecret})
	} else {
		err = m.custody.Delete(ctx, secretKey)
	}
	if err != nil {
		return restore(errors.New("oauth client secret custody write failed"))
	}
	if err = m.store.ActivateAuthorizedConnection(ctx, connectionID, accountEpoch, authorized, bind, "oauth credential available", m.now().UnixMilli()); err != nil {
		return restore(err)
	}
	return nil
}

// preDiscoveryMCPReason explains why a hosted MCP connection authorized with
// operator-configured OAuth, before Sum discovered the server's own
// authorization server, needs authorizing again.
const preDiscoveryMCPReason = "this connection was authorized with an operator-configured OAuth client, not by its hosted MCP server's own authorization server; run oauth start to authorize it again"

// errAuthorizationReplaced reports that an authorization completed while a
// refresh was in flight. The completed authorization's credential is current;
// whatever the refresh produced, a refreshed credential or a failure, is
// dropped.
var errAuthorizationReplaced = errors.New("a new authorization completed while the refresh was in flight; its credential is current and the refresh's outcome was discarded")

// errConnectionRemoved reports that the connection was removed before a
// refresh's outcome could be recorded.
var errConnectionRemoved = errors.New("connection was removed before the oauth refresh settled")

// credentialBindingReason explains why a credential issued under another
// OAuth client or authorization server than the connection's config is never
// refreshed.
const credentialBindingReason = "the stored credential was issued under a different OAuth client or authorization server than the connection's OAuth config, so its refresh token is not sent; run oauth start to authorize it again"

// custodyUnavailableReason explains a connection whose credential custody a
// refresh could not read, and how it recovers.
const custodyUnavailableReason = "credential custody is unavailable; the next renewal or oauth refresh recovers the connection once custody is readable again, or run oauth start to authorize it again"

// custodyRecoveredPrefix begins the reason a refresh records when it moves a
// connection out of unavailable.
const custodyRecoveredPrefix = "credential custody recovered: "

// RecoveryDue reports whether an unavailable connection's credential custody
// reads cleanly again, so a refresh can settle the status its credential
// supports.
func RecoveryDue(status, credentialState string) bool {
	return status == store.ConnectionUnavailable && credentialState != StateUnavailable && credentialState != StateLocked
}

// IdentityUnverifiedReason explains a connection whose refreshed credential is
// stored but not yet usable, because the identity check after its token
// response did not complete. Restore gives the same reason to a connection
// whose preserved credential is unverified.
const IdentityUnverifiedReason = "oauth credential was renewed but its account could not be verified yet, so it is not used; renewal and oauth refresh retry the check, with no new token request while its access token is valid; if the check keeps failing, run oauth start to authorize it again"

// identityTokenRejectedReason explains an unverified credential renewed
// because the identity endpoint refused its access token: the renewed one is
// verified by the next refresh, and a refusal of it too is conclusive.
const identityTokenRejectedReason = "the identity endpoint rejected the unverified oauth credential's access token, so it was renewed with its refresh token and is not used yet; the next renewal or oauth refresh verifies it; if the identity endpoint rejects the renewed one too, run oauth start to authorize it again"

// identityTokenRefusedReason explains an unverified credential whose access
// token, just issued by a token request, the identity endpoint refused: the
// next refresh renews it once more, and a refusal of that one is conclusive.
const identityTokenRefusedReason = "the identity endpoint rejected the renewed oauth credential's access token, so it is not used; the next renewal or oauth refresh renews it once more; if the identity endpoint rejects that one too, run oauth start to authorize it again"

// identityRefusedAfterRenewalReason explains a connection whose credential,
// obtained because the identity endpoint refused the access token before it,
// was refused too: no further token or identity request is sent.
const identityRefusedAfterRenewalReason = "the identity endpoint also rejected the access token renewed after it rejected the previous one, so no further token or identity request is sent; run oauth start to authorize it again"

// Values of Credential.IdentityRefusal. A refusal of an access token issued
// after an earlier refusal in the same grant, with no acceptance since, is
// conclusive: the grant needs a new authorization.
const (
	// identityRefused marks a credential whose own access token, issued by
	// a token request, the identity endpoint refused. The credential that
	// replaces it is the one fresh attempt.
	identityRefused = "refused"
	// identityRenewedAfterRefusal marks a credential obtained by a token
	// request after a refusal and not accepted since. A refusal of its
	// access token requires a new authorization.
	identityRenewedAfterRefusal = "renewed_after_refusal"
)

// identityRenewalAfterRefusalFailedReason explains an unverified credential
// whose access token the identity endpoint refused, and whose renewal with
// its refresh token then failed without a definite answer: nothing about the
// grant was decided, so the next refresh tries the renewal again.
const identityRenewalAfterRefusalFailedReason = "the identity endpoint rejected the unverified oauth credential's access token, and renewing it with its refresh token could not complete, so it is not used; the next renewal or oauth refresh tries the renewal again; if it keeps failing, run oauth start to authorize it again"

// custodyWriteFailedReason explains a connection whose refresh could not
// record its outcome in credential custody: custody still holds a credential
// that is not ready, and the health gives that credential's state.
const custodyWriteFailedReason = "credential custody could not record the outcome of the last oauth refresh, so the credential it holds is not used; the next renewal or oauth refresh tries again; if it keeps failing, run oauth start to authorize it again"

// identityTokenRejectedWithoutRefreshReason explains an unverified credential
// whose access token the identity endpoint refused and which has no refresh
// token to renew it with.
const identityTokenRejectedWithoutRefreshReason = "the identity endpoint rejected the unverified oauth credential's access token and it has no refresh token; run oauth start to authorize it again"

// errCustodyWrite reports that a settlement could not write credential
// custody; nothing after that write was applied.
var errCustodyWrite = errors.New("oauth credential custody write failed")

func issuedUnder(config store.OAuthConfig) IssuedUnder {
	return IssuedUnder{Issuer: config.Issuer, Resource: config.Resource, ClientID: config.ClientID, TokenEndpoint: config.TokenEndpoint}
}

func sameOAuthConfig(a, b store.OAuthConfig) bool {
	return a.AccountEpoch == b.AccountEpoch && a.ClientID == b.ClientID && a.TokenEndpoint == b.TokenEndpoint && a.Issuer == b.Issuer && a.Resource == b.Resource && a.UpdatedAt == b.UpdatedAt
}

// heldConnectionStatus reports a status only the operator or custody moves a
// connection out of; no refresh outcome changes it, except that a refresh that
// read the credential moves an unavailable connection out (see
// settleCredential).
func heldConnectionStatus(status string) bool {
	switch status {
	case store.ConnectionPaused, store.ConnectionLocked, store.ConnectionUnavailable:
		return true
	default:
		return false
	}
}

// credentialOutcome is the state change one refresh, or the host's retirement
// of a credential, makes: a refreshed credential to store and activate, or a
// custody state and connection status to record.
type credentialOutcome struct {
	credential      *Credential
	credentialState string
	status          string
	reason          string
	// unverified, when set, records that the credential stays unverified
	// after an identity check that did not complete: the connection keeps
	// its status and its health gives this reason. An unavailable connection
	// whose credential the refresh read becomes expired instead.
	unverified string
	// pending, with an unverified credentialState, is the health reason a
	// connection whose health reads ready gets while its credential waits
	// for the identity check this refresh sends next. The status is left to
	// the settlement after that check.
	pending string
}

// settleCredential applies an outcome under the connection lock as one guarded
// step. It applies only while the connection keeps the epoch and OAuth config
// the outcome was produced under, and, when read is given, the credential the
// refresh read: an authorization that completed meanwhile wins, and the
// outcome is dropped, success and failure alike. A paused or locked connection
// keeps its status; a rotated refresh token is still stored for it, because
// the previous one is already spent. An unavailable connection keeps its
// status too unless the refresh read its credential from custody: custody is
// then readable again, and the connection takes the active, expired, or
// reauth_required status the outcome records, with a reason saying it
// recovered. The stored health is a cache that every surface reports through
// ReportedHealth, so a health write that fails never shows ready over a
// credential custody does not offer. The settlement still keeps that cache
// fresh: an outcome that stores a credential as unverified records the
// unverified health before the custody write, and a custody write that fails
// ends the settlement with an error before any status change, with the health
// giving the state custody holds (see custodyWriteFailed). A status and
// reason the connection already has are not written again.
//
// Once begun, a settlement finishes even if the caller gives up meanwhile:
// after a token request a rotated refresh token is spent, and a half-applied
// outcome would leave custody and status disagreeing. Refresh never begins
// one after its own context ended unless its token request may have reached
// the provider.
func (m *Manager) settleCredential(ctx context.Context, under store.OAuthConfig, read *Credential, outcome credentialOutcome) error {
	ctx = context.WithoutCancel(ctx)
	connectionID, accountEpoch := under.ConnectionID, under.AccountEpoch
	credentialKey := CredentialKey(connectionID, accountEpoch)
	unlock := m.store.LockConnection(connectionID)
	defer unlock()
	connection, err := m.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return err
	}
	if connection.AccountEpoch != accountEpoch {
		return fmt.Errorf("%w before the oauth refresh settled", errConnectionIdentityChanged)
	}
	if connection.Status == store.ConnectionRemoved {
		return errConnectionRemoved
	}
	current, err := m.store.LoadOAuthConfig(ctx, connectionID)
	if err != nil {
		return err
	}
	if !sameOAuthConfig(current, under) {
		return errAuthorizationReplaced
	}
	snapshot := snapshotCredential(ctx, m.custody, credentialKey)
	if read != nil && (!snapshot.exists || snapshot.record.Credential != *read) {
		return errAuthorizationReplaced
	}
	now := m.now().UnixMilli()
	// An outcome that stores a credential as unverified writes the
	// unverified health first, so the stored health is fresh before custody
	// changes. A failed health write does not stop the custody write, which
	// keeps a renewed credential; it is tried again after it when the
	// outcome records one, and readers report custody's state over the
	// stale ready health meanwhile (ReportedHealth).
	if healthReason := cmp.Or(outcome.unverified, outcome.pending); healthReason != "" && outcome.credentialState == StateUnverified && connection.HealthState == StateReady && connection.Status != store.ConnectionUnavailable {
		if m.noteUnverified(ctx, connection, healthReason, now) == nil {
			connection.HealthState, connection.HealthReason = StateUnverified, healthReason
		}
	}
	// A custody write that fails stops the settlement before any status
	// change, so no connection is activated over a credential custody still
	// holds in another state.
	switch {
	case outcome.credential != nil && outcome.credentialState != "":
		// One write, so the credential is never readable in another state.
		if err = m.custody.PutState(ctx, credentialKey, *outcome.credential, outcome.credentialState); err != nil {
			return m.custodyWriteFailed(ctx, connection, credentialKey, now)
		}
	case outcome.credential != nil:
		if err = m.custody.Put(ctx, credentialKey, *outcome.credential); err != nil {
			return m.custodyWriteFailed(ctx, connection, credentialKey, now)
		}
	case outcome.credentialState != "" && snapshot.exists:
		if err = m.custody.MarkState(ctx, credentialKey, outcome.credentialState); err != nil {
			return m.custodyWriteFailed(ctx, connection, credentialKey, now)
		}
	}
	if outcome.unverified != "" {
		if connection.Status != store.ConnectionUnavailable || read == nil {
			return m.noteUnverified(ctx, connection, outcome.unverified, now)
		}
		// Custody reads again, so the connection leaves unavailable; its
		// credential is not usable yet.
		outcome.status, outcome.reason = store.ConnectionExpired, outcome.unverified
	}
	held := heldConnectionStatus(connection.Status)
	if held && connection.Status == store.ConnectionUnavailable && read != nil {
		switch outcome.status {
		case store.ConnectionActive, store.ConnectionExpired, store.ConnectionReauthRequired:
			held = false
			outcome.reason = custodyRecoveredPrefix + outcome.reason
		}
	}
	switch {
	case outcome.status == "":
		return nil
	case held:
		// A paused connection keeps its status, but its health stops
		// reporting a credential that is verified now.
		if connection.Status == store.ConnectionPaused && outcome.status == store.ConnectionActive && connection.HealthState == StateUnverified {
			_, err = m.store.UpdateConnectionHealth(ctx, connectionID, StateReady, outcome.reason, now)
			return err
		}
		return nil
	case outcome.status == store.ConnectionActive:
		if !activatableConnectionStatus(connection.Status) {
			return nil
		}
		if err = m.store.ActivateConnectionForEpoch(ctx, connectionID, accountEpoch, outcome.reason, now); err != nil {
			cleanupCtx, cleanupCancel := context.WithTimeout(ctx, 5*time.Second)
			cleanupErr := m.settleFailedActivation(cleanupCtx, connectionID, accountEpoch, credentialKey, snapshot)
			cleanupCancel()
			if cleanupErr != nil {
				return errors.Join(err, errors.New("oauth credential custody settlement failed"))
			}
			return err
		}
		return nil
	case connection.Status == outcome.status && connection.HealthState == outcome.status && connection.HealthReason == outcome.reason:
		// A retry that changes nothing writes nothing: no row update, no
		// event, and no second invalidation.
		return nil
	default:
		_, err = m.store.SetConnectionStatus(ctx, connectionID, outcome.status, outcome.reason, now)
		return err
	}
}

// noteUnverified records, in the connection's health only, that its
// credential is unverified and why. The status stays: an unverified
// credential is never used for a provider request whatever the status, so
// pending provider questions and action intents are left as they are. A
// locked connection keeps the health its lock gave it, and a health that
// already says this is not written again.
func (m *Manager) noteUnverified(ctx context.Context, connection store.Connection, reason string, now int64) error {
	if connection.Status == store.ConnectionLocked || (connection.HealthState == StateUnverified && connection.HealthReason == reason) {
		return nil
	}
	_, err := m.store.UpdateConnectionHealth(ctx, connection.ConnectionID, StateUnverified, reason, now)
	return err
}

// custodyWriteFailed ends a settlement whose custody write failed, with
// errCustodyWrite. Custody holds what it held before, or what the failed
// write left, and no outcome after the write was applied. Unless custody
// holds a ready credential, the connection's health gives the state it does
// hold, with custodyWriteFailedReason, so it neither reads ready nor reports
// an outcome custody did not record. The status is unchanged; a locked or
// unavailable connection keeps the health its status gave it, and a health
// that already says this is not written again.
func (m *Manager) custodyWriteFailed(ctx context.Context, connection store.Connection, credentialKey string, now int64) error {
	state := m.custody.State(ctx, credentialKey)
	if state == StateReady || connection.Status == store.ConnectionLocked || connection.Status == store.ConnectionUnavailable || (connection.HealthState == state && connection.HealthReason == custodyWriteFailedReason) {
		return errCustodyWrite
	}
	if _, err := m.store.UpdateConnectionHealth(ctx, connection.ConnectionID, state, custodyWriteFailedReason, now); err != nil {
		return errors.Join(errCustodyWrite, err)
	}
	return errCustodyWrite
}

// RetirePreDiscoveryCredentials asks every hosted MCP connection authorized
// before Sum discovered its server's own authorization server (a config
// without an issuer, as schema v12 wrote it) to authorize again. Its
// credential is marked reauth_required without any request, so neither its
// access token nor its refresh token is sent again. The host runs this when it
// starts, before it serves a request or renews a credential.
func (m *Manager) RetirePreDiscoveryCredentials(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	configs, err := m.store.ListOAuthConfigs(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, config := range configs {
		if !store.HostedMCPProvider(config.Provider) || config.Issuer != "" {
			continue
		}
		err = m.settleCredential(ctx, config, nil, credentialOutcome{credentialState: StateReauthRequired, status: store.ConnectionReauthRequired, reason: preDiscoveryMCPReason})
		if err != nil && !errors.Is(err, errConnectionIdentityChanged) && !errors.Is(err, errConnectionRemoved) && !errors.Is(err, errAuthorizationReplaced) {
			failures = append(failures, fmt.Errorf("retire pre-discovery connection credential: %w", err))
		}
	}
	return errors.Join(failures...)
}

// CompleteAuth exchanges an authorization response for a credential. For a
// hosted MCP connection registered without its member and workspace it returns
// the identity the token response carried: bound at once with
// IdentityConfirmAccept, or held for ConfirmIdentity with
// IdentityConfirmPrompt. It returns nil for every other connection.
func (m *Manager) CompleteAuth(ctx context.Context, input CallbackInput) (*store.IdentityBinding, error) {
	if input.ConnectionID == "" || input.AttemptID == "" || input.State == "" || input.Code == "" {
		return nil, errors.New("oauth callback requires attempt, connection, state, and code")
	}
	attempt, err := m.store.InspectOAuthAttempt(ctx, input.AttemptID)
	if err != nil {
		return nil, store.ErrOAuthCallbackRejected
	}
	if attempt.ConnectionID != input.ConnectionID {
		return nil, store.ErrOAuthCallbackRejected
	}
	now := m.now().UnixMilli()
	connection, err := m.store.InspectConnection(ctx, input.ConnectionID)
	if err != nil {
		return nil, err
	}
	if connection.AccountEpoch != attempt.AccountEpoch {
		return nil, errors.New("oauth callback does not match the current connection epoch")
	}
	if connection.Status == store.ConnectionRemoved {
		return nil, errors.New("oauth callback belongs to a removed connection")
	}
	unbound := store.ConnectionUnbound(connection)
	if unbound && input.IdentityConfirmation != IdentityConfirmPrompt && input.IdentityConfirmation != IdentityConfirmAccept {
		return nil, ErrIdentityConfirmationRequired
	}
	if !m.relayValid(ctx, attempt, input, now) {
		return nil, errors.New("oauth callback relay authentication failed")
	}
	stateSum := sha256.Sum256([]byte(input.State))
	if err = m.store.ConsumeOAuthAttempt(ctx, input.ConnectionID, attempt.AccountEpoch, input.AttemptID, hex.EncodeToString(stateSum[:]), now); err != nil {
		if errors.Is(err, store.ErrOAuthAttemptExpired) {
			// Consumption marked the attempt expired, so the sweep never
			// returns it: its verifier and client secret go now.
			m.retireLoopbackAttempt(input.AttemptID)
			m.discardVerifier(ctx, input.AttemptID)
			m.discardAttemptClientSecret(ctx, input.AttemptID)
		}
		return nil, err
	}
	m.retireLoopbackAttempt(input.AttemptID)
	hostedMCP := store.HostedMCPProvider(attempt.Provider)
	// A consumed attempt is never completed again, so its client secret
	// leaves custody on every exit; activation copies it to the epoch first.
	var clientSecret string
	if secret, secretErr := m.custody.Get(ctx, attemptClientSecretKey(input.AttemptID)); secretErr == nil {
		clientSecret = secret.Credential.AccessToken
	}
	defer m.discardAttemptClientSecret(ctx, input.AttemptID)
	if hostedMCP {
		if issuerErr := checkAuthorizationResponseIssuer(attempt, input.Issuer); issuerErr != nil {
			m.discardVerifier(ctx, input.AttemptID)
			return nil, issuerErr
		}
	}
	verifierRecord, err := m.custody.Get(ctx, verifierKey(input.AttemptID))
	if err != nil || verifierRecord.Credential.AccessToken == "" {
		return nil, errors.New("oauth PKCE verifier is unavailable")
	}
	values := url.Values{}
	values.Set("grant_type", "authorization_code")
	values.Set("code", input.Code)
	values.Set("redirect_uri", attempt.RedirectURI)
	values.Set("client_id", attempt.ClientID)
	values.Set("code_verifier", verifierRecord.Credential.AccessToken)
	if attempt.Resource != "" {
		values.Set("resource", attempt.Resource)
	}
	if !hostedMCP && clientSecret != "" {
		values.Set("client_secret", clientSecret)
	}
	token, errorCode, err := m.tokenRequest(ctx, attempt.TokenEndpoint, values)
	m.discardVerifier(ctx, input.AttemptID)
	if err != nil {
		switch {
		case errorCode == "invalid_grant":
			m.setConnectionStatus(context.WithoutCancel(ctx), input.ConnectionID, store.ConnectionReauthRequired, "provider rejected the authorization grant")
		case hostedMCP && errorCode == "invalid_client":
			m.setConnectionStatus(context.WithoutCancel(ctx), input.ConnectionID, store.ConnectionReauthRequired, rejectedMCPClientReason)
			return nil, errors.New(rejectedMCPClientReason)
		}
		return nil, err
	}
	credential := Credential{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, TokenType: token.TokenType}
	if token.ExpiresIn > 0 {
		credential.ExpiresAt = m.now().Add(time.Duration(token.ExpiresIn) * time.Second).UnixMilli()
	}
	if unbound {
		identity, identityErr := returnedHostedMCPIdentity(token)
		if identityErr != nil {
			return nil, identityErr
		}
		if input.IdentityConfirmation == IdentityConfirmAccept {
			if err = m.activateAuthorization(ctx, attempt, credential, "", &identity); err != nil {
				return nil, err
			}
			return &store.IdentityBinding{ConnectionIdentity: identity, State: store.IdentityBindingBound}, nil
		}
		m.heldMu.Lock()
		m.held[input.AttemptID] = heldIdentity{connectionID: input.ConnectionID, attempt: attempt, credential: credential, identity: identity, expiresAt: m.now().Add(identityConfirmationWindow)}
		m.heldMu.Unlock()
		return &store.IdentityBinding{ConnectionIdentity: identity, State: store.IdentityBindingPending}, nil
	}
	if hostedMCP {
		err = verifyHostedMCPIdentity(connection, token, true)
	} else {
		err = m.verifyIdentity(ctx, connection, attempt, token)
	}
	if err != nil {
		return nil, err
	}
	return nil, m.activateAuthorization(ctx, attempt, credential, clientSecret, nil)
}

// ConfirmIdentity settles the identity a prompt-mode completion held for an
// unbound hosted MCP connection. Accepting binds the connection to it and
// activates the credential; declining discards the credential and leaves the
// connection unbound. Either way the held identity is gone afterwards.
func (m *Manager) ConfirmIdentity(ctx context.Context, connectionID, attemptID string, accept bool) (*store.IdentityBinding, error) {
	m.heldMu.Lock()
	held, ok := m.held[attemptID]
	if ok && held.connectionID == connectionID {
		delete(m.held, attemptID)
	} else {
		ok = false
	}
	m.heldMu.Unlock()
	if !ok || !m.now().Before(held.expiresAt) {
		return nil, errors.New("no returned identity awaits confirmation for this connection and attempt: it was already settled, it expired, or authorization restarted; run oauth start again")
	}
	if !accept {
		return &store.IdentityBinding{ConnectionIdentity: held.identity, State: store.IdentityBindingDeclined}, nil
	}
	// Held identities belong to hosted MCP connections, which use public
	// clients without a client secret.
	if err := m.activateAuthorization(ctx, held.attempt, held.credential, "", &held.identity); err != nil {
		return nil, err
	}
	return &store.IdentityBinding{ConnectionIdentity: held.identity, State: store.IdentityBindingBound}, nil
}

// returnedHostedMCPIdentity reads the member and workspace a hosted MCP token
// response names for an unbound connection. Both ids must be returned
// nonempty and plain; the workspace name, shown to the operator, loses control and format
// characters and is bounded.
func returnedHostedMCPIdentity(token tokenResponse) (store.ConnectionIdentity, error) {
	if token.UserID == "" || token.WorkspaceID == "" {
		return store.ConnectionIdentity{}, errors.New("oauth identity verification failed: token response carried no user and workspace identity")
	}
	if !plainIdentifier(token.UserID) || !plainIdentifier(token.WorkspaceID) {
		return store.ConnectionIdentity{}, errors.New("oauth identity verification failed: token response carried a malformed user or workspace identity")
	}
	return store.ConnectionIdentity{AccountID: token.UserID, WorkspaceID: token.WorkspaceID, WorkspaceName: displayName(token.WorkspaceName)}, nil
}

func plainIdentifier(value string) bool {
	if len(value) > 256 {
		return false
	}
	for _, r := range value {
		if r == utf8.RuneError || unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func displayName(value string) string {
	var cleaned strings.Builder
	count := 0
	for _, r := range value {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if count == 100 {
			break
		}
		cleaned.WriteRune(r)
		count++
	}
	return strings.TrimSpace(cleaned.String())
}

func (m *Manager) discardAttemptClientSecret(ctx context.Context, attemptID string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	_ = m.custody.Delete(cleanupCtx, attemptClientSecretKey(attemptID))
	cancel()
}

func (m *Manager) discardVerifier(ctx context.Context, attemptID string) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	_ = m.custody.Delete(cleanupCtx, verifierKey(attemptID))
	cancel()
}

// rejectedMCPClientReason is the connection reason recorded when a hosted MCP
// authorization server no longer recognizes the registered client. Sum does
// not register a replacement on its own; the operator does so explicitly.
const rejectedMCPClientReason = "authorization server rejected the registered OAuth client; rerun oauth start with --register-client to register a new client"

// checkAuthorizationResponseIssuer applies RFC 9207: an iss parameter must
// equal the discovered issuer, and it must be present when the authorization
// server advertises that it always sends one.
func checkAuthorizationResponseIssuer(attempt store.OAuthAttempt, issuer string) error {
	if issuer == "" {
		if attempt.IssuerParameterRequired {
			return errors.New("authorization response omitted the issuer the authorization server promises, so this authorization attempt is now used up and its code was not exchanged; run oauth start again with the same --redirect-uri (the registered client is reused), sign in, and complete with --redirect-url-stdin, pasting the browser's full address unchanged")
		}
		return nil
	}
	if issuer != attempt.Issuer {
		return errors.New("authorization response came from a different issuer than the discovered authorization server, so this authorization attempt is now used up and its code was not exchanged; run oauth start again with the same --redirect-uri and paste the full address the browser shows after signing in")
	}
	return nil
}

// verifyHostedMCPIdentity binds a hosted MCP token response to the
// connection: user_id must name the connection's account and workspace_id its
// workspace. The access token is never sent anywhere to learn identity. An
// authorization code exchange must return both ids nonempty. A refresh
// response is not documented to carry them, so on refresh each id is
// optional: an id returned must match the bound one, an id not returned
// (absent, empty, or null) is accepted, and any mismatch fails the refresh,
// which then stores nothing.
func verifyHostedMCPIdentity(connection store.Connection, token tokenResponse, required bool) error {
	if required && (token.UserID == "" || token.WorkspaceID == "") {
		return errors.New("oauth identity verification failed: token response carried no user and workspace identity")
	}
	if connection.WorkspaceID == "" {
		return errors.New("oauth identity verification failed: hosted MCP connection names no workspace")
	}
	if token.UserID != "" && token.UserID != connection.AccountID {
		return errors.New("oauth identity verification failed: browser account does not match the connection account")
	}
	if token.WorkspaceID != "" && token.WorkspaceID != connection.WorkspaceID {
		return errors.New("oauth identity verification failed: provider workspace does not match the connection workspace")
	}
	return nil
}

func (m *Manager) discardEpochCustody(ctx context.Context, connectionID, accountEpoch string, allProofs bool) error {
	if connectionID == "" || accountEpoch == "" {
		return errors.New("connection and account epoch are required for credential cleanup")
	}
	m.dropHeldIdentities(connectionID)
	attemptEpoch := accountEpoch
	proofEpoch := accountEpoch
	if allProofs {
		attemptEpoch = ""
		proofEpoch = ""
	}
	attempts, err := m.store.ListOAuthAttempts(ctx, connectionID, attemptEpoch)
	if err != nil {
		return err
	}
	proofRefs, err := m.store.ListSettlementProofRefs(ctx, connectionID, proofEpoch)
	if err != nil {
		return err
	}
	artifactErr := m.discardAttemptArtifacts(ctx, attempts)
	deleteErrs := []error{artifactErr}
	for _, row := range proofRefs {
		if row.ConnectionID != connectionID || (proofEpoch != "" && row.AccountEpoch != proofEpoch) {
			continue
		}
		deleteErrs = append(deleteErrs, m.deleteOwnedSettlementProof(ctx, row))
	}
	return errors.Join(append(deleteErrs,
		m.custody.Delete(ctx, CredentialKey(connectionID, accountEpoch)),
		m.custody.Delete(ctx, clientSecretKey(connectionID, accountEpoch)),
		m.custody.Delete(ctx, relaySecretKey(connectionID, accountEpoch)),
	)...)
}

// deleteOwnedSettlementProof deletes only a custody record whose journal tuple
// derives exactly the stored reference and whose plaintext credential role is a
// settlement proof. Substituted refs and wrong-role credentials are outside the
// cleanup contract and are never deleted through a journaled pointer.
func (m *Manager) deleteOwnedSettlementProof(ctx context.Context, row store.SettlementProofRefRow) error {
	derivedRef := row.DerivedRef()
	if row.SettlementReceiptRef != derivedRef {
		return nil
	}
	if m.custody.State(ctx, derivedRef) == StateUnavailable {
		return nil
	}
	record, err := m.custody.Get(ctx, derivedRef)
	if err != nil {
		return err
	}
	if record.Credential.TokenType != "settlement-proof" {
		return nil
	}
	return m.custody.Delete(ctx, derivedRef)
}

func (m *Manager) DiscardEpoch(ctx context.Context, connectionID, accountEpoch string) error {
	return m.discardEpochCustody(ctx, connectionID, accountEpoch, false)
}

// DiscardConnection removes every settlement-proof custody record still
// referenced by the connection across all historical epochs, then performs the
// ordinary credential cleanup for its final active epoch. Connection removal is
// terminal, so no proof can still be needed for a live retry.
func (m *Manager) DiscardConnection(ctx context.Context, connectionID, accountEpoch string) error {
	return m.discardEpochCustody(ctx, connectionID, accountEpoch, true)
}

func (m *Manager) CredentialState(ctx context.Context, connectionID string) string {
	connection, err := m.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return StateUnavailable
	}
	return m.custody.State(ctx, CredentialKey(connectionID, connection.AccountEpoch))
}

// Refresh renews the connection's credential with its refresh token. Every
// state change it makes, after a request or instead of one, goes through
// settleCredential, so a refresh never overrides a pause, a lock, or an
// authorization that completed while it ran. It also refreshes an unavailable
// connection: once custody reads cleanly again, the connection takes the
// status its credential supports.
//
// A refresh records nothing when its own context has ended and its token
// request cannot have reached the provider: either it was never made, or the
// transport shows it never got a connection to write it on. A request
// timeout, a renewal timeout, a client disconnect, or host shutdown is then
// not a custody or provider failure, and the connection keeps the state it
// had. Once the request may have reached the provider, its outcome is
// recorded even if the context ends, including a rotated refresh token from
// a response that arrived. A failure before transmission with the context
// still live, such as a DNS, connect, or TLS failure, is recorded as a failed
// refresh. Refresh makes no discovery or metadata request.
//
// Operator OAuth verifies a token response's identity with a request of its
// own. It first stores the renewed credential as unverified, because the
// provider may already have spent the refresh token it replaced, and custody
// never offers an unverified credential for a provider request. A match then
// marks it ready and activates the connection. Only a definite mismatch, a
// response naming every account field with none the connection's, puts the
// previous credential back as reauth_required and asks for a new
// authorization. Any other failure, including an empty or partial response or
// the context ending, leaves the credential unverified: the connection keeps
// its status, so pending provider questions and action intents are untouched,
// and only its health says why.
//
// The next refresh verifies an unverified credential with its stored access
// token, sending no token request while that token is still valid. If the
// identity endpoint refuses that access token (401 or 403), the refresh
// renews it with the stored refresh token instead, and the refresh after that
// verifies the new credential. A renewal there that fails with anything but
// a definite invalid_grant or invalid_client decides nothing: the credential
// stays unverified, the status stays, and the next refresh tries again. One
// refresh therefore sends at most one token request and one identity request.
//
// A refusal (401 or 403) is conclusive only once a fresh token was tried. The
// credential records the refusals since its grant was last accepted
// (Credential.IdentityRefusal): a credential renewed because the access token
// before it was refused is marked identityRenewedAfterRefusal, and a refusal of
// its own access token then requires a new authorization, with no further
// token or identity request. A refusal of an access token a token request
// just issued, with no earlier refusal, marks it identityRefused, so the
// credential that replaces it is the fresh attempt. A transient failure keeps
// the mark; a match clears it in the same write that marks the credential
// ready. A grant whose identity endpoint refuses every access token therefore
// reaches reauth_required after at most three token and three identity
// requests.
func (m *Manager) Refresh(ctx context.Context, connectionID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	config, err := m.store.LoadOAuthConfig(ctx, connectionID)
	if err != nil {
		return StateUnavailable, err
	}
	connection, err := m.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return StateUnavailable, err
	}
	if connection.AccountEpoch != config.AccountEpoch {
		return StateReauthRequired, errors.New("oauth config belongs to a replaced connection epoch")
	}
	if connection.Status != store.ConnectionActive && connection.Status != store.ConnectionExpired && connection.Status != store.ConnectionUnavailable {
		return StateUnavailable, errors.New("connection cannot refresh OAuth credentials in its current state")
	}
	var read *Credential
	// mayHaveSent turns true once the token request may have reached the
	// provider.
	mayHaveSent := false
	stopped := func() (string, error) {
		return m.CredentialState(context.WithoutCancel(ctx), connectionID), fmt.Errorf("oauth refresh stopped before it sent a token request, and recorded nothing: %w", context.Cause(ctx))
	}
	settle := func(state string, cause error, outcome credentialOutcome) (string, error) {
		if !mayHaveSent && ctx.Err() != nil {
			// The outcome may come from the cancellation itself, such as
			// custody refusing a cancelled read or a dial abandoned for it,
			// and the provider saw nothing, so it is not recorded.
			return stopped()
		}
		settleErr := m.settleCredential(ctx, config, read, outcome)
		switch {
		case settleErr == nil:
			return state, cause
		case errors.Is(settleErr, errConnectionIdentityChanged):
			return StateReauthRequired, settleErr
		case errors.Is(settleErr, errAuthorizationReplaced):
			return m.CredentialState(ctx, connectionID), settleErr
		case outcome.credential != nil && outcome.credentialState != StateReady && !errors.Is(settleErr, errCustodyWrite):
			return StateUnavailable, settleErr
		default:
			// Report the state custody actually holds, never the one the
			// outcome meant to reach: a custody write that failed left
			// custody readable, holding what it held before.
			return m.CredentialState(context.WithoutCancel(ctx), connectionID), errors.Join(cause, settleErr)
		}
	}
	reauthorize := func(reason string, cause error) (string, error) {
		return settle(StateReauthRequired, cause, credentialOutcome{credentialState: StateReauthRequired, status: store.ConnectionReauthRequired, reason: reason})
	}
	hostedMCP := store.HostedMCPProvider(config.Provider)
	if hostedMCP && config.Issuer == "" {
		// Authorized before schema v13 with an operator-configured client:
		// that grant is not one the hosted MCP server's authorization server
		// issued, so it is never refreshed as one. The host also retires such
		// credentials when it starts.
		return reauthorize(preDiscoveryMCPReason, errors.New(preDiscoveryMCPReason))
	}
	record, err := m.custody.Get(ctx, CredentialKey(connectionID, config.AccountEpoch))
	if err != nil {
		return settle(StateUnavailable, errors.New("credential custody is unavailable"), credentialOutcome{status: store.ConnectionUnavailable, reason: custodyUnavailableReason})
	}
	read = &record.Credential
	// A credential carries the client and authorization server it was issued
	// under, and its refresh token goes nowhere else. Every hosted MCP
	// credential Sum issued carries that binding. An operator-configured
	// OAuth credential stored by an earlier release carries none; it is
	// refreshed under the current config, as that release did, and stamped
	// with it.
	under := issuedUnder(config)
	if bound := record.Credential.IssuedUnder; bound != under && (bound != IssuedUnder{} || hostedMCP) {
		return reauthorize(credentialBindingReason, errors.New(credentialBindingReason))
	}
	state := m.CredentialState(ctx, connectionID)
	if state == StateReady {
		if connection.Status == store.ConnectionUnavailable {
			return settle(StateReady, nil, credentialOutcome{status: store.ConnectionActive, reason: "oauth credential available"})
		}
		return state, nil
	}
	if state == StateReauthRequired || record.State == StateReauthRequired {
		return reauthorize("provider revoked the refresh grant", errors.New("credential requires interactive reauthentication"))
	}
	if state == StateLocked || state == StateUnavailable {
		reason := "credential custody is not ready"
		if state == StateUnavailable {
			reason = custodyUnavailableReason
		}
		return settle(state, errors.New("credential custody is not ready"), credentialOutcome{status: state, reason: reason})
	}
	identityEndpoint := config.IdentityEndpoint
	if identityEndpoint == "" {
		identityEndpoint = identityEndpointFor(connection.Provider, connection.ServerURL, "")
	}
	identityAttempt := store.OAuthAttempt{IdentityEndpoint: identityEndpoint}
	// stillUnverified leaves the stored credential unverified: the
	// connection keeps its status, and its health gives the reason.
	stillUnverified := func(reason string, cause error) (string, error) {
		return settle(StateUnverified, cause, credentialOutcome{unverified: reason})
	}
	// verified marks the stored credential ready and activates the
	// connection. A refusal mark is cleared in the same custody write, so a
	// later refusal starts counting again.
	verified := func(stored Credential, reason string) (string, error) {
		outcome := credentialOutcome{credentialState: StateReady, status: store.ConnectionActive, reason: reason}
		if stored.IdentityRefusal != "" {
			stored.IdentityRefusal = ""
			outcome.credential = &stored
		}
		return settle(StateReady, nil, outcome)
	}
	// tokenRejected is set when the identity endpoint refused the stored
	// unverified credential's access token. The refresh then renews it, and
	// sends no second identity request: the next refresh verifies the new
	// credential, so one refresh sends at most one identity request.
	tokenRejected := false
	if state == StateUnverified && !hostedMCP && (record.Credential.ExpiresAt == 0 || record.Credential.ExpiresAt > m.now().UnixMilli()) {
		// A renewed credential whose identity check did not complete: check
		// it again with its own access token. Its refresh token stays unsent
		// unless the endpoint refuses that access token.
		if ctx.Err() != nil {
			return stopped()
		}
		err = m.verifyIdentity(ctx, connection, identityAttempt, tokenResponse{AccessToken: record.Credential.AccessToken, TokenType: record.Credential.TokenType})
		switch {
		case err == nil:
			return verified(record.Credential, "oauth credential identity verified")
		case errors.Is(err, errIdentityMismatch):
			return reauthorize("refreshed credential does not belong to the connection account", err)
		case !errors.Is(err, errIdentityTokenRejected):
			return stillUnverified(IdentityUnverifiedReason, err)
		case record.Credential.IdentityRefusal == identityRenewedAfterRefusal:
			// This credential is the fresh attempt that followed a refusal,
			// and its access token is refused too.
			return reauthorize(identityRefusedAfterRenewalReason, err)
		case record.Credential.RefreshToken == "":
			return reauthorize(identityTokenRejectedWithoutRefreshReason, err)
		}
		tokenRejected = true
	}
	if record.Credential.RefreshToken == "" {
		return settle(StateExpired, errors.New("credential expired and has no refresh token"), credentialOutcome{credentialState: StateExpired, status: store.ConnectionExpired, reason: "access token expired without a refresh token"})
	}
	values := url.Values{}
	values.Set("grant_type", "refresh_token")
	values.Set("refresh_token", record.Credential.RefreshToken)
	values.Set("client_id", config.ClientID)
	if config.Resource != "" {
		values.Set("resource", config.Resource)
	}
	if config.HasClientSecret {
		secret, secretErr := m.custody.Get(ctx, clientSecretKey(config.ConnectionID, config.AccountEpoch))
		if secretErr != nil || secret.Credential.AccessToken == "" {
			return StateUnavailable, errors.New("oauth client secret is unavailable")
		}
		values.Set("client_secret", secret.Credential.AccessToken)
	}
	if ctx.Err() != nil {
		return stopped()
	}
	var sent transmission
	token, errorCode, err := m.tokenRequest(sent.trace(ctx), config.TokenEndpoint, values)
	mayHaveSent = sent.mayHaveSent()
	if err != nil {
		if errorCode == "invalid_grant" {
			return reauthorize("provider revoked the refresh grant", errors.New("credential requires interactive reauthentication"))
		}
		if hostedMCP && errorCode == "invalid_client" {
			return reauthorize(rejectedMCPClientReason, errors.New(rejectedMCPClientReason))
		}
		if tokenRejected && errorCode != "invalid_client" {
			// Renewing a credential whose access token the identity
			// endpoint refused decided nothing about the grant, and that
			// access token has not expired: the credential stays
			// unverified, the status stays, and the next refresh tries
			// the renewal again.
			return stillUnverified(identityRenewalAfterRefusalFailedReason, err)
		}
		return settle(StateExpired, err, credentialOutcome{status: store.ConnectionExpired, reason: "oauth token refresh failed"})
	}
	credential := record.Credential
	credential.IssuedUnder = under
	credential.AccessToken = token.AccessToken
	credential.TokenType = token.TokenType
	if token.RefreshToken != "" {
		credential.RefreshToken = token.RefreshToken
	}
	if token.ExpiresIn > 0 {
		credential.ExpiresAt = m.now().Add(time.Duration(token.ExpiresIn) * time.Second).UnixMilli()
	} else {
		credential.ExpiresAt = 0
	}
	// A credential renewed after a refusal, in this refresh or an earlier
	// one with no acceptance since, is the fresh attempt: a refusal of its
	// access token is conclusive.
	credential.IdentityRefusal = ""
	if !hostedMCP && (tokenRejected || record.Credential.IdentityRefusal != "") {
		credential.IdentityRefusal = identityRenewedAfterRefusal
	}
	if hostedMCP {
		if err = verifyHostedMCPIdentity(connection, token, false); err != nil {
			return reauthorize("refreshed credential does not belong to the connection account and workspace", err)
		}
		return settle(StateReady, nil, credentialOutcome{credential: &credential, status: store.ConnectionActive, reason: "oauth credential renewed"})
	}
	// Operator OAuth keeps the renewed credential, unverified, before its
	// identity request: the provider may already have retired the refresh
	// token it replaced, so a process that stops during that request still
	// has the live one. A connection whose health reads ready says it is
	// unverified first, with the reason that stands if the check is
	// interrupted.
	pending := IdentityUnverifiedReason
	if tokenRejected {
		pending = identityTokenRejectedReason
	}
	if kept, keepErr := settle(StateUnverified, nil, credentialOutcome{credential: &credential, credentialState: StateUnverified, pending: pending}); keepErr != nil {
		return kept, keepErr
	}
	previous := record.Credential
	read = &credential
	if tokenRejected {
		return stillUnverified(identityTokenRejectedReason, errors.New("oauth identity verification endpoint rejected the stored access token; the renewed credential is verified by the next refresh"))
	}
	err = m.verifyIdentity(ctx, connection, identityAttempt, token)
	switch {
	case err == nil:
		return verified(credential, "oauth credential renewed")
	case errors.Is(err, errIdentityMismatch):
		// Another account's credential is not kept: custody holds the
		// previous one again, unusable, until a new authorization.
		return settle(StateReauthRequired, err, credentialOutcome{credential: &previous, credentialState: StateReauthRequired, status: store.ConnectionReauthRequired, reason: "refreshed credential does not belong to the connection account"})
	case errors.Is(err, errIdentityTokenRejected) && credential.IdentityRefusal == identityRenewedAfterRefusal:
		return reauthorize(identityRefusedAfterRenewalReason, err)
	case errors.Is(err, errIdentityTokenRejected):
		// The first refusal since the grant was last accepted: the
		// credential that replaces this one is the fresh attempt.
		refused := credential
		refused.IdentityRefusal = identityRefused
		return settle(StateUnverified, err, credentialOutcome{credential: &refused, credentialState: StateUnverified, unverified: identityTokenRefusedReason})
	default:
		return stillUnverified(IdentityUnverifiedReason, err)
	}
}

// RenewExpired refreshes every connection whose credential custody holds
// expired or unverified, or whose unavailable custody reads again.
func (m *Manager) RenewExpired(ctx context.Context) error {
	if err := m.SweepExpiredAttempts(ctx); err != nil {
		return err
	}
	configs, err := m.store.ListOAuthConfigs(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, config := range configs {
		connection, inspectErr := m.store.InspectConnection(ctx, config.ConnectionID)
		if inspectErr != nil || connection.AccountEpoch != config.AccountEpoch {
			continue
		}
		state := m.CredentialState(ctx, config.ConnectionID)
		switch connection.Status {
		case store.ConnectionActive, store.ConnectionExpired:
			if state != StateExpired && state != StateUnverified {
				continue
			}
		default:
			if !RecoveryDue(connection.Status, state) {
				continue
			}
		}
		refreshCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err = m.Refresh(refreshCtx, config.ConnectionID)
		cancel()
		if err != nil {
			failures = append(failures, fmt.Errorf("renew connection credential: %w", err))
		}
	}
	return errors.Join(failures...)
}
