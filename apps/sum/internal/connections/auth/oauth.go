package auth

import (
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
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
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
}

type loopbackCallback struct {
	server   *http.Server
	listener net.Listener
}

type FlowInput struct {
	Config       store.OAuthConfig
	ClientSecret string
	RelaySecret  string
	TTL          time.Duration
}

type StartResult struct {
	AttemptID        string `json:"attempt_id"`
	AuthorizationURL string `json:"authorization_url"`
	ExpiresAt        int64  `json:"expires_at"`
}

type CallbackInput struct {
	ConnectionID   string
	AttemptID      string
	State          string
	Code           string
	RelayTime      int64
	RelaySignature string
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	WorkspaceID  string `json:"workspace_id"`
	BotID        string `json:"bot_id"`
	Error        string `json:"error"`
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
	return &Manager{store: store, custody: custody, client: client, now: now, loopback: make(map[string]*loopbackCallback)}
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
	})
	return err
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

func (m *Manager) discardAttemptArtifacts(ctx context.Context, attempts []store.OAuthAttempt) error {
	var err error
	for _, attempt := range attempts {
		m.closeLoopbackAttempt(attempt.AttemptID)
		err = errors.Join(err, m.custody.Delete(ctx, verifierKey(attempt.AttemptID)))
	}
	return err
}

func (m *Manager) SweepExpiredAttempts(ctx context.Context) error {
	expired, err := m.store.ExpireOAuthAttempts(ctx, m.now().UnixMilli())
	if err != nil {
		return err
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err = errors.Join(err, m.discardAttemptArtifacts(cleanupCtx, expired))
	cancel()
	return err
}

func identityEndpointFor(provider, serverURL, configured string) string {
	if configured != "" {
		return configured
	}
	parsed, err := url.Parse(serverURL)
	if err != nil || parsed.Host == "" {
		return ""
	}
	switch provider {
	case "notion":
		parsed.Path = strings.TrimSuffix(parsed.Path, "/") + "/v1/users/me"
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
		state, code := states[0], codes[0]
		callbackCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := m.CompleteAuth(callbackCtx, CallbackInput{ConnectionID: connectionID, AttemptID: attemptID, State: state, Code: code})
		cancel()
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
	if connection.Status == store.ConnectionRemoved || connection.Status == store.ConnectionLocked || connection.Status == store.ConnectionUnavailable {
		return result, errors.New("connection cannot start OAuth in its current state")
	}
	if input.TTL <= 0 {
		input.TTL = 10 * time.Minute
	}
	if input.TTL > 30*time.Minute {
		return result, errors.New("oauth attempt TTL is too long")
	}
	identityEndpoint := identityEndpointFor(connection.Provider, connection.ServerURL, input.Config.IdentityEndpoint)
	if identityEndpoint == "" || !validEndpoint(input.Config.AuthEndpoint, false) || !validEndpoint(input.Config.TokenEndpoint, false) || !validEndpoint(identityEndpoint, false) || !validRedirect(input.Config.Mode, input.Config.RedirectURI) {
		return result, errors.New("oauth endpoints or redirect URI are not valid for the selected mode")
	}
	now := m.now().UnixMilli()
	input.Config.UpdatedAt = now
	input.Config.IdentityEndpoint = identityEndpoint
	input.Config.HasClientSecret = input.ClientSecret != ""
	input.Config.HasRelaySecret = input.RelaySecret != ""
	if input.Config.Mode == "relay" && input.RelaySecret == "" {
		return result, errors.New("relay mode requires a configured relay secret")
	}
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
	if input.ClientSecret != "" {
		if err = m.custody.Put(ctx, clientSecretKey(connection.ConnectionID, connection.AccountEpoch), Credential{AccessToken: input.ClientSecret}); err != nil {
			return result, errors.New("client secret custody write failed")
		}
	} else {
		_ = m.custody.Delete(ctx, clientSecretKey(connection.ConnectionID, connection.AccountEpoch))
	}
	if input.RelaySecret != "" {
		if err = m.custody.Put(ctx, relaySecretKey(connection.ConnectionID, connection.AccountEpoch), Credential{AccessToken: input.RelaySecret}); err != nil {
			return result, errors.New("relay secret custody write failed")
		}
	} else {
		_ = m.custody.Delete(ctx, relaySecretKey(connection.ConnectionID, connection.AccountEpoch))
	}
	if err = m.store.SaveOAuthConfig(ctx, input.Config, now); err != nil {
		return result, err
	}
	if err = m.custody.Put(ctx, verifierKey(attemptID), Credential{AccessToken: verifier}); err != nil {
		return result, errors.New("PKCE verifier custody write failed")
	}
	stateSum := sha256.Sum256([]byte(state))
	expires := now + input.TTL.Milliseconds()
	attempt := store.OAuthAttempt{AttemptID: attemptID, ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, Provider: connection.Provider, Mode: input.Config.Mode, ClientID: input.Config.ClientID, AuthEndpoint: input.Config.AuthEndpoint, TokenEndpoint: input.Config.TokenEndpoint, IdentityEndpoint: identityEndpoint, RedirectURI: input.Config.RedirectURI, Scopes: append([]string{}, input.Config.Scopes...), CodeChallenge: challenge, ExpiresAt: expires}
	var callback *loopbackCallback
	if input.Config.Mode == "loopback" {
		callback, err = m.startLoopbackCallback(connection.ConnectionID, attemptID, input.Config.RedirectURI, expires)
		if err != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_ = m.custody.Delete(cleanupCtx, verifierKey(attemptID))
			cancel()
			return result, err
		}
	}
	if err = m.store.CreateOAuthAttempt(ctx, attempt, hex.EncodeToString(stateSum[:]), now); err != nil {
		if callback != nil {
			shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			_ = callback.server.Shutdown(shutdownCtx)
			shutdownCancel()
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_ = m.custody.Delete(cleanupCtx, verifierKey(attemptID))
		cancel()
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
	authURL.RawQuery = query.Encode()
	return StartResult{AttemptID: attemptID, AuthorizationURL: authURL.String(), ExpiresAt: expires}, nil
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

func (m *Manager) tokenRequest(ctx context.Context, endpoint string, values url.Values) (tokenResponse, bool, error) {
	var token tokenResponse
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return token, false, errors.New("oauth token endpoint is invalid")
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	response, err := m.client.Do(request)
	if err != nil {
		return token, false, errors.New("oauth token endpoint request failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	if err != nil {
		return token, false, errors.New("oauth token response could not be read")
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		invalidGrant := false
		if len(body) > 0 {
			var failure tokenResponse
			if json.Unmarshal(body, &failure) == nil {
				invalidGrant = failure.Error == "invalid_grant"
			}
		}
		return token, invalidGrant, fmt.Errorf("oauth token endpoint rejected the request with status %d", response.StatusCode)
	}
	if err = json.Unmarshal(body, &token); err != nil || token.AccessToken == "" {
		return token, false, errors.New("oauth token response was not a valid token document")
	}
	if token.TokenType == "" {
		token.TokenType = "Bearer"
	}
	return token, false, nil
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

func accountIdentityValues(provider string, document any) []string {
	switch provider {
	case "google":
		return identityPathValues(document, "sub", "email")
	case "github":
		return identityPathValues(document, "id", "login")
	case "notion":
		return identityPathValues(document, "id", "bot.owner.user.id", "workspace_id")
	default:
		return nil
	}
}

func notionWorkspaceIdentityValues(document any) []string {
	return identityPathValues(document, "workspace_id", "bot.workspace_id")
}

func identityMatch(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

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
	body, err := io.ReadAll(io.LimitReader(response.Body, 64*1024+1))
	if err != nil || len(body) > 64*1024 {
		return errors.New("oauth identity verification response could not be read")
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return errors.New("oauth identity verification endpoint rejected the credential")
	}
	var document any
	if err = json.Unmarshal(body, &document); err != nil {
		return errors.New("oauth identity verification response was not valid JSON")
	}
	accountValues := accountIdentityValues(connection.Provider, document)
	if connection.Provider == "notion" && token.BotID != "" {
		accountValues = append(accountValues, token.BotID)
	}
	if !identityMatch(accountValues, connection.AccountID) {
		return errors.New("oauth identity verification failed: browser account does not match the connection account")
	}
	if connection.Provider == "notion" && connection.WorkspaceID != "" {
		workspaceValues := notionWorkspaceIdentityValues(document)
		if token.WorkspaceID != "" {
			workspaceValues = append(workspaceValues, token.WorkspaceID)
		}
		if !identityMatch(workspaceValues, connection.WorkspaceID) {
			return errors.New("oauth identity verification failed: provider workspace does not match the connection workspace")
		}
	}
	return nil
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
	case store.ConnectionActive, store.ConnectionExpired, store.ConnectionReauthRequired:
		return true
	default:
		return false
	}
}

func restoreCredentialSnapshot(ctx context.Context, custody Custody, key string, snapshot credentialSnapshot) error {
	if !snapshot.exists {
		return custody.Delete(ctx, key)
	}
	if err := custody.Put(ctx, key, snapshot.record.Credential); err != nil {
		return err
	}
	if snapshot.record.State != "" && snapshot.record.State != StateReady {
		return custody.MarkState(ctx, key, snapshot.record.State)
	}
	return nil
}

func (m *Manager) settleFailedActivation(ctx context.Context, connectionID, accountEpoch, credentialKey string, snapshot credentialSnapshot) error {
	connection, err := m.store.InspectConnection(ctx, connectionID)
	if err == nil && (connection.AccountEpoch != accountEpoch || connection.Status == store.ConnectionRemoved) {
		return m.custody.Delete(ctx, credentialKey)
	}
	return restoreCredentialSnapshot(ctx, m.custody, credentialKey, snapshot)
}

func (m *Manager) writeCredentialAndActivate(ctx context.Context, connectionID, accountEpoch string, credential Credential, reason string) error {
	credentialKey := CredentialKey(connectionID, accountEpoch)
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
	snapshot := snapshotCredential(ctx, m.custody, credentialKey)
	if err = m.custody.Put(ctx, credentialKey, credential); err != nil {
		return errors.New("oauth credential custody write failed")
	}
	if err = m.store.ActivateConnectionForEpoch(ctx, connectionID, accountEpoch, reason, m.now().UnixMilli()); err != nil {
		activationErr := err
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		cleanupErr := m.settleFailedActivation(cleanupCtx, connectionID, accountEpoch, credentialKey, snapshot)
		cleanupCancel()
		if cleanupErr != nil {
			return errors.Join(activationErr, errors.New("oauth credential custody settlement failed"))
		}
		return activationErr
	}
	return nil
}

func (m *Manager) CompleteAuth(ctx context.Context, input CallbackInput) error {
	if input.ConnectionID == "" || input.AttemptID == "" || input.State == "" || input.Code == "" {
		return errors.New("oauth callback requires attempt, connection, state, and code")
	}
	attempt, err := m.store.InspectOAuthAttempt(ctx, input.AttemptID)
	if err != nil {
		return store.ErrOAuthCallbackRejected
	}
	if attempt.ConnectionID != input.ConnectionID {
		return store.ErrOAuthCallbackRejected
	}
	now := m.now().UnixMilli()
	connection, err := m.store.InspectConnection(ctx, input.ConnectionID)
	if err != nil {
		return err
	}
	if connection.AccountEpoch != attempt.AccountEpoch {
		return errors.New("oauth callback does not match the current connection epoch")
	}
	if connection.Status == store.ConnectionRemoved {
		return errors.New("oauth callback belongs to a removed connection")
	}
	if !m.relayValid(ctx, attempt, input, now) {
		return errors.New("oauth callback relay authentication failed")
	}
	stateSum := sha256.Sum256([]byte(input.State))
	if err = m.store.ConsumeOAuthAttempt(ctx, input.ConnectionID, attempt.AccountEpoch, input.AttemptID, hex.EncodeToString(stateSum[:]), now); err != nil {
		return err
	}
	verifierRecord, err := m.custody.Get(ctx, verifierKey(input.AttemptID))
	if err != nil || verifierRecord.Credential.AccessToken == "" {
		return errors.New("oauth PKCE verifier is unavailable")
	}
	values := url.Values{}
	values.Set("grant_type", "authorization_code")
	values.Set("code", input.Code)
	values.Set("redirect_uri", attempt.RedirectURI)
	values.Set("client_id", attempt.ClientID)
	values.Set("code_verifier", verifierRecord.Credential.AccessToken)
	if secret, secretErr := m.custody.Get(ctx, clientSecretKey(attempt.ConnectionID, attempt.AccountEpoch)); secretErr == nil && secret.Credential.AccessToken != "" {
		values.Set("client_secret", secret.Credential.AccessToken)
	}
	token, invalidGrant, err := m.tokenRequest(ctx, attempt.TokenEndpoint, values)
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	_ = m.custody.Delete(cleanupCtx, verifierKey(input.AttemptID))
	cancel()
	if err != nil {
		if invalidGrant {
			m.setConnectionStatus(context.WithoutCancel(ctx), input.ConnectionID, store.ConnectionReauthRequired, "provider rejected the authorization grant")
		}
		return err
	}
	if err = m.verifyIdentity(ctx, connection, attempt, token); err != nil {
		return err
	}
	credential := Credential{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, TokenType: token.TokenType}
	if token.ExpiresIn > 0 {
		credential.ExpiresAt = m.now().Add(time.Duration(token.ExpiresIn) * time.Second).UnixMilli()
	}
	return m.writeCredentialAndActivate(ctx, input.ConnectionID, attempt.AccountEpoch, credential, "oauth credential available")
}

func (m *Manager) discardEpochCustody(ctx context.Context, connectionID, accountEpoch string, allProofs bool) error {
	if connectionID == "" || accountEpoch == "" {
		return errors.New("connection and account epoch are required for credential cleanup")
	}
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
	if connection.Status != store.ConnectionActive && connection.Status != store.ConnectionExpired {
		return StateUnavailable, errors.New("connection cannot refresh OAuth credentials in its current state")
	}
	record, err := m.custody.Get(ctx, CredentialKey(connectionID, config.AccountEpoch))
	if err != nil {
		m.setConnectionStatus(ctx, connectionID, store.ConnectionUnavailable, "credential custody is unavailable")
		return StateUnavailable, errors.New("credential custody is unavailable")
	}
	state := m.CredentialState(ctx, connectionID)
	if state == StateReady {
		return state, nil
	}
	if state == StateReauthRequired || record.State == StateReauthRequired {
		m.setConnectionStatus(ctx, connectionID, store.ConnectionReauthRequired, "provider revoked the refresh grant")
		return StateReauthRequired, errors.New("credential requires interactive reauthentication")
	}
	if state == StateLocked || state == StateUnavailable {
		m.setConnectionStatus(ctx, connectionID, state, "credential custody is not ready")
		return state, errors.New("credential custody is not ready")
	}
	if record.Credential.RefreshToken == "" {
		_ = m.custody.MarkState(ctx, CredentialKey(connectionID, config.AccountEpoch), StateExpired)
		m.setConnectionStatus(ctx, connectionID, store.ConnectionExpired, "access token expired without a refresh token")
		return StateExpired, errors.New("credential expired and has no refresh token")
	}
	values := url.Values{}
	values.Set("grant_type", "refresh_token")
	values.Set("refresh_token", record.Credential.RefreshToken)
	values.Set("client_id", config.ClientID)
	if config.HasClientSecret {
		secret, secretErr := m.custody.Get(ctx, clientSecretKey(config.ConnectionID, config.AccountEpoch))
		if secretErr != nil || secret.Credential.AccessToken == "" {
			return StateUnavailable, errors.New("oauth client secret is unavailable")
		}
		values.Set("client_secret", secret.Credential.AccessToken)
	}
	token, invalidGrant, err := m.tokenRequest(ctx, config.TokenEndpoint, values)
	if err != nil {
		if invalidGrant {
			_ = m.custody.MarkState(context.WithoutCancel(ctx), CredentialKey(connectionID, config.AccountEpoch), StateReauthRequired)
			m.setConnectionStatus(context.WithoutCancel(ctx), connectionID, store.ConnectionReauthRequired, "provider revoked the refresh grant")
			return StateReauthRequired, errors.New("credential requires interactive reauthentication")
		}
		m.setConnectionStatus(context.WithoutCancel(ctx), connectionID, store.ConnectionExpired, "oauth token refresh failed")
		return StateExpired, err
	}
	credential := record.Credential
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
	identityEndpoint := config.IdentityEndpoint
	if identityEndpoint == "" {
		identityEndpoint = identityEndpointFor(connection.Provider, connection.ServerURL, "")
	}
	identityAttempt := store.OAuthAttempt{IdentityEndpoint: identityEndpoint}
	if err = m.verifyIdentity(ctx, connection, identityAttempt, token); err != nil {
		return StateUnavailable, err
	}
	if err = m.writeCredentialAndActivate(ctx, connectionID, config.AccountEpoch, credential, "oauth credential renewed"); err != nil {
		if errors.Is(err, errConnectionIdentityChanged) {
			return StateReauthRequired, err
		}
		return StateUnavailable, err
	}
	return StateReady, nil
}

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
		if inspectErr != nil || connection.AccountEpoch != config.AccountEpoch || (connection.Status != store.ConnectionActive && connection.Status != store.ConnectionExpired) {
			continue
		}
		if m.CredentialState(ctx, config.ConnectionID) != StateExpired {
			continue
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
