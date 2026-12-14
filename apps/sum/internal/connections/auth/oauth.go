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
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			err = errors.Join(err, callback.server.Shutdown(ctx))
			cancel()
			_ = callback.listener.Close()
		}
	})
	return err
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
		} else {
			state, code := states[0], codes[0]
			callbackCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			err := m.CompleteAuth(callbackCtx, CallbackInput{ConnectionID: connectionID, AttemptID: attemptID, State: state, Code: code})
			cancel()
			if err != nil {
				http.Error(w, "OAuth authorization could not be completed; return to Sum for the exact error.", http.StatusBadRequest)
			} else {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = w.Write([]byte("Sum connection authorization is complete. You may close this browser tab.\n"))
			}
		}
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
	if !validEndpoint(input.Config.AuthEndpoint, false) || !validEndpoint(input.Config.TokenEndpoint, false) || !validRedirect(input.Config.Mode, input.Config.RedirectURI) {
		return result, errors.New("oauth endpoints or redirect URI are not valid for the selected mode")
	}
	now := m.now().UnixMilli()
	input.Config.UpdatedAt = now
	input.Config.HasClientSecret = input.ClientSecret != ""
	input.Config.HasRelaySecret = input.RelaySecret != ""
	if input.Config.Mode == "relay" && input.RelaySecret == "" {
		return result, errors.New("relay mode requires a configured relay secret")
	}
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
	}
	if input.RelaySecret != "" {
		if err = m.custody.Put(ctx, relaySecretKey(connection.ConnectionID, connection.AccountEpoch), Credential{AccessToken: input.RelaySecret}); err != nil {
			return result, errors.New("relay secret custody write failed")
		}
	}
	if err = m.store.SaveOAuthConfig(ctx, input.Config, now); err != nil {
		return result, err
	}
	if err = m.custody.Put(ctx, verifierKey(attemptID), Credential{AccessToken: verifier}); err != nil {
		return result, errors.New("PKCE verifier custody write failed")
	}
	stateSum := sha256.Sum256([]byte(state))
	expires := now + input.TTL.Milliseconds()
	attempt := store.OAuthAttempt{AttemptID: attemptID, ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, Provider: connection.Provider, Mode: input.Config.Mode, RedirectURI: input.Config.RedirectURI, CodeChallenge: challenge, ExpiresAt: expires}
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

func (m *Manager) relayValid(ctx context.Context, config store.OAuthConfig, input CallbackInput, now int64) bool {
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

func (m *Manager) CompleteAuth(ctx context.Context, input CallbackInput) error {
	if input.ConnectionID == "" || input.AttemptID == "" || input.State == "" || input.Code == "" {
		return errors.New("oauth callback requires attempt, connection, state, and code")
	}
	config, err := m.store.LoadOAuthConfig(ctx, input.ConnectionID)
	if err != nil {
		return err
	}
	now := m.now().UnixMilli()
	connection, err := m.store.InspectConnection(ctx, input.ConnectionID)
	if err != nil {
		return err
	}
	if connection.AccountEpoch != config.AccountEpoch {
		return errors.New("oauth callback does not match the current connection epoch")
	}
	if connection.Status == store.ConnectionRemoved {
		return errors.New("oauth callback belongs to a removed connection")
	}
	if !m.relayValid(ctx, config, input, now) {
		return errors.New("oauth callback relay authentication failed")
	}
	stateSum := sha256.Sum256([]byte(input.State))
	if err = m.store.ConsumeOAuthAttempt(ctx, input.ConnectionID, config.AccountEpoch, input.AttemptID, hex.EncodeToString(stateSum[:]), now); err != nil {
		return err
	}
	verifierRecord, err := m.custody.Get(ctx, verifierKey(input.AttemptID))
	if err != nil || verifierRecord.Credential.AccessToken == "" {
		return errors.New("oauth PKCE verifier is unavailable")
	}
	values := url.Values{}
	values.Set("grant_type", "authorization_code")
	values.Set("code", input.Code)
	values.Set("redirect_uri", config.RedirectURI)
	values.Set("client_id", config.ClientID)
	values.Set("code_verifier", verifierRecord.Credential.AccessToken)
	if config.HasClientSecret {
		secret, secretErr := m.custody.Get(ctx, clientSecretKey(config.ConnectionID, config.AccountEpoch))
		if secretErr != nil || secret.Credential.AccessToken == "" {
			return errors.New("oauth client secret is unavailable")
		}
		values.Set("client_secret", secret.Credential.AccessToken)
	}
	token, invalidGrant, err := m.tokenRequest(ctx, config.TokenEndpoint, values)
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	_ = m.custody.Delete(cleanupCtx, verifierKey(input.AttemptID))
	cancel()
	if err != nil {
		if invalidGrant {
			_, _ = m.store.SetConnectionStatus(context.WithoutCancel(ctx), input.ConnectionID, store.ConnectionReauthRequired, "provider rejected the authorization grant", m.now().UnixMilli())
		}
		return err
	}
	credential := Credential{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, TokenType: token.TokenType}
	if token.ExpiresIn > 0 {
		credential.ExpiresAt = m.now().Add(time.Duration(token.ExpiresIn) * time.Second).UnixMilli()
	}
	connection, err = m.store.InspectConnection(ctx, input.ConnectionID)
	if err != nil {
		return err
	}
	if connection.AccountEpoch != config.AccountEpoch {
		return errors.New("connection identity changed before the OAuth callback completed")
	}
	if connection.Status == store.ConnectionRemoved {
		return errors.New("connection was removed before the OAuth callback completed")
	}
	if err = m.custody.Put(ctx, CredentialKey(input.ConnectionID, config.AccountEpoch), credential); err != nil {
		return errors.New("oauth credential custody write failed")
	}
	if connection.Status == store.ConnectionReauthRequired || connection.Status == store.ConnectionExpired {
		if _, err = m.store.SetConnectionStatus(ctx, input.ConnectionID, store.ConnectionActive, "oauth credential renewed", m.now().UnixMilli()); err != nil {
			return err
		}
	}
	_, err = m.store.UpdateConnectionHealth(ctx, input.ConnectionID, StateReady, "oauth credential available", m.now().UnixMilli())
	return err
}

func (m *Manager) DiscardEpoch(ctx context.Context, connectionID, accountEpoch string) error {
	if connectionID == "" || accountEpoch == "" {
		return errors.New("connection and account epoch are required for credential cleanup")
	}
	return errors.Join(
		m.custody.Delete(ctx, CredentialKey(connectionID, accountEpoch)),
		m.custody.Delete(ctx, clientSecretKey(connectionID, accountEpoch)),
		m.custody.Delete(ctx, relaySecretKey(connectionID, accountEpoch)),
	)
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
		_, _ = m.store.SetConnectionStatus(ctx, connectionID, store.ConnectionUnavailable, "credential custody is unavailable", m.now().UnixMilli())
		return StateUnavailable, errors.New("credential custody is unavailable")
	}
	state := m.CredentialState(ctx, connectionID)
	if state == StateReady {
		return state, nil
	}
	if state == StateReauthRequired || record.State == StateReauthRequired {
		_, _ = m.store.SetConnectionStatus(ctx, connectionID, store.ConnectionReauthRequired, "provider revoked the refresh grant", m.now().UnixMilli())
		return StateReauthRequired, errors.New("credential requires interactive reauthentication")
	}
	if state == StateLocked || state == StateUnavailable {
		_, _ = m.store.SetConnectionStatus(ctx, connectionID, state, "credential custody is not ready", m.now().UnixMilli())
		return state, errors.New("credential custody is not ready")
	}
	if record.Credential.RefreshToken == "" {
		_ = m.custody.MarkState(ctx, CredentialKey(connectionID, config.AccountEpoch), StateExpired)
		_, _ = m.store.SetConnectionStatus(ctx, connectionID, store.ConnectionExpired, "access token expired without a refresh token", m.now().UnixMilli())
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
			_, _ = m.store.SetConnectionStatus(context.WithoutCancel(ctx), connectionID, store.ConnectionReauthRequired, "provider revoked the refresh grant", m.now().UnixMilli())
			return StateReauthRequired, errors.New("credential requires interactive reauthentication")
		}
		_, _ = m.store.SetConnectionStatus(context.WithoutCancel(ctx), connectionID, store.ConnectionExpired, "oauth token refresh failed", m.now().UnixMilli())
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
	connection, err = m.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return StateUnavailable, err
	}
	if connection.AccountEpoch != config.AccountEpoch {
		return StateReauthRequired, errors.New("connection identity changed before the OAuth refresh completed")
	}
	if connection.Status == store.ConnectionRemoved {
		return StateUnavailable, errors.New("connection was removed before the OAuth refresh completed")
	}
	if err = m.custody.Put(ctx, CredentialKey(connectionID, config.AccountEpoch), credential); err != nil {
		return StateUnavailable, errors.New("refreshed credential custody write failed")
	}
	if connection.Status == store.ConnectionExpired || connection.Status == store.ConnectionReauthRequired {
		if _, err = m.store.SetConnectionStatus(ctx, connectionID, store.ConnectionActive, "oauth credential renewed", m.now().UnixMilli()); err != nil {
			return StateUnavailable, err
		}
	}
	if _, err = m.store.UpdateConnectionHealth(ctx, connectionID, StateReady, "oauth credential renewed", m.now().UnixMilli()); err != nil {
		return StateUnavailable, err
	}
	return StateReady, nil
}

func (m *Manager) RenewExpired(ctx context.Context) error {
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
