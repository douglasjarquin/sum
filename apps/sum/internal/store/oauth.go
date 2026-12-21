package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
)

var ErrOAuthCallbackRejected = errors.New("oauth callback rejected: attempt, state, connection, or expiration did not match")

// ErrOAuthAttemptExpired is the ErrOAuthCallbackRejected a completion gets
// when its attempt's lifetime ended before the sweep marked it expired.
// Consumption marks the attempt expired, so the sweep never returns it, and
// the caller discards its artifacts instead.
var ErrOAuthAttemptExpired = fmt.Errorf("%w", ErrOAuthCallbackRejected)

type OAuthConfig struct {
	ConnectionID     string   `json:"connection_id"`
	AccountEpoch     string   `json:"account_epoch"`
	Provider         string   `json:"provider"`
	ClientID         string   `json:"client_id"`
	AuthEndpoint     string   `json:"auth_endpoint"`
	TokenEndpoint    string   `json:"token_endpoint"`
	IdentityEndpoint string   `json:"identity_endpoint,omitempty"`
	RedirectURI      string   `json:"redirect_uri"`
	Scopes           []string `json:"scopes"`
	Mode             string   `json:"mode"`
	HasClientSecret  bool     `json:"has_client_secret,omitempty"`
	HasRelaySecret   bool     `json:"has_relay_secret,omitempty"`
	// Issuer, Resource, and IssuerParameterRequired describe a hosted MCP
	// connection's discovered authorization server and its registered public
	// client. They are empty for operator-configured OAuth.
	Issuer                  string `json:"issuer,omitempty"`
	Resource                string `json:"resource,omitempty"`
	IssuerParameterRequired bool   `json:"issuer_parameter_required,omitempty"`
	UpdatedAt               int64  `json:"updated_at"`
}

type OAuthAttempt struct {
	AttemptID               string   `json:"attempt_id"`
	ConnectionID            string   `json:"connection_id"`
	AccountEpoch            string   `json:"account_epoch"`
	Provider                string   `json:"provider"`
	Mode                    string   `json:"mode"`
	ClientID                string   `json:"client_id"`
	AuthEndpoint            string   `json:"auth_endpoint"`
	TokenEndpoint           string   `json:"token_endpoint"`
	IdentityEndpoint        string   `json:"identity_endpoint,omitempty"`
	RedirectURI             string   `json:"redirect_uri"`
	Scopes                  []string `json:"scopes"`
	CodeChallenge           string   `json:"code_challenge"`
	Issuer                  string   `json:"issuer,omitempty"`
	Resource                string   `json:"resource,omitempty"`
	IssuerParameterRequired bool     `json:"issuer_parameter_required,omitempty"`
	Status                  string   `json:"status"`
	ExpiresAt               int64    `json:"expires_at"`
	ConsumedAt              int64    `json:"consumed_at,omitempty"`
	CreatedAt               int64    `json:"created_at"`
}

func validateOAuthConfig(config OAuthConfig) error {
	if config.ConnectionID == "" || config.AccountEpoch == "" || !validProvider(config.Provider) || config.ClientID == "" || config.AuthEndpoint == "" || config.TokenEndpoint == "" || config.RedirectURI == "" {
		return errors.New("oauth config requires connection, epoch, provider, client id, endpoints, and redirect URI")
	}
	if config.Mode != "loopback" && config.Mode != "relay" {
		return errors.New("oauth mode must be loopback or relay")
	}
	if config.Scopes == nil {
		return errors.New("oauth scopes must be an explicit JSON slice")
	}
	return validateOAuthAuthorizationKind(config.Provider, config.Issuer, config.Resource, config.IdentityEndpoint, config.IssuerParameterRequired, config.HasClientSecret)
}

// validateOAuthAuthorizationKind keeps hosted MCP and operator-configured
// OAuth records from mixing: a hosted MCP record always names its discovered
// issuer and protected resource, never an identity endpoint or client secret,
// and an operator-configured record never carries discovery fields.
func validateOAuthAuthorizationKind(provider, issuer, resource, identityEndpoint string, issuerParameterRequired, hasClientSecret bool) error {
	if HostedMCPProvider(provider) {
		if issuer == "" || resource == "" {
			return errors.New("hosted MCP oauth requires the discovered issuer and protected resource")
		}
		if identityEndpoint != "" || hasClientSecret {
			return errors.New("hosted MCP oauth takes no identity endpoint or client secret")
		}
		return nil
	}
	if issuer != "" || resource != "" || issuerParameterRequired {
		return errors.New("operator-configured oauth takes no discovered issuer or resource")
	}
	return nil
}

// saveOAuthConfigTx records the OAuth config a connection's current
// credential was issued under. Only a completed authorization's activation
// writes it, inside the same transaction, so an unfinished start never changes
// what the live credential refreshes against.
func saveOAuthConfigTx(ctx context.Context, tx *sql.Tx, config OAuthConfig, now int64) error {
	if err := validateOAuthConfig(config); err != nil {
		return err
	}
	scopes, err := json.Marshal(append([]string{}, config.Scopes...))
	if err != nil {
		return err
	}
	var currentEpoch string
	err = tx.QueryRowContext(ctx, `SELECT account_epoch FROM connections WHERE connection_id=?`, config.ConnectionID).Scan(&currentEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("connection not found")
	}
	if err != nil {
		return err
	}
	if currentEpoch != config.AccountEpoch {
		return errors.New("oauth config does not match the current connection epoch")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO oauth_configs(connection_id,account_epoch,provider,client_id,auth_endpoint,token_endpoint,identity_endpoint,redirect_uri,scopes_json,mode,has_client_secret,has_relay_secret,issuer,resource,issuer_parameter_required,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(connection_id) DO UPDATE SET account_epoch=excluded.account_epoch,provider=excluded.provider,client_id=excluded.client_id,auth_endpoint=excluded.auth_endpoint,token_endpoint=excluded.token_endpoint,identity_endpoint=excluded.identity_endpoint,redirect_uri=excluded.redirect_uri,scopes_json=excluded.scopes_json,mode=excluded.mode,has_client_secret=excluded.has_client_secret,has_relay_secret=excluded.has_relay_secret,issuer=excluded.issuer,resource=excluded.resource,issuer_parameter_required=excluded.issuer_parameter_required,updated_at=excluded.updated_at`, config.ConnectionID, config.AccountEpoch, config.Provider, config.ClientID, config.AuthEndpoint, config.TokenEndpoint, config.IdentityEndpoint, config.RedirectURI, string(scopes), config.Mode, config.HasClientSecret, config.HasRelaySecret, config.Issuer, config.Resource, config.IssuerParameterRequired, now)
	return err
}

// OAuthConfigFromAttempt is the config a credential obtained by completing the
// attempt was issued under.
func OAuthConfigFromAttempt(attempt OAuthAttempt, hasClientSecret bool) OAuthConfig {
	return OAuthConfig{ConnectionID: attempt.ConnectionID, AccountEpoch: attempt.AccountEpoch, Provider: attempt.Provider, ClientID: attempt.ClientID, AuthEndpoint: attempt.AuthEndpoint, TokenEndpoint: attempt.TokenEndpoint, IdentityEndpoint: attempt.IdentityEndpoint, RedirectURI: attempt.RedirectURI, Scopes: append([]string{}, attempt.Scopes...), Mode: attempt.Mode, HasClientSecret: hasClientSecret, HasRelaySecret: attempt.Mode == "relay", Issuer: attempt.Issuer, Resource: attempt.Resource, IssuerParameterRequired: attempt.IssuerParameterRequired}
}

func scanOAuthConfig(row interface{ Scan(...any) error }) (OAuthConfig, error) {
	var config OAuthConfig
	var scopes string
	err := row.Scan(&config.ConnectionID, &config.AccountEpoch, &config.Provider, &config.ClientID, &config.AuthEndpoint, &config.TokenEndpoint, &config.IdentityEndpoint, &config.RedirectURI, &scopes, &config.Mode, &config.HasClientSecret, &config.HasRelaySecret, &config.Issuer, &config.Resource, &config.IssuerParameterRequired, &config.UpdatedAt)
	if err != nil {
		return config, err
	}
	config.Scopes = []string{}
	if err = json.Unmarshal([]byte(scopes), &config.Scopes); err != nil {
		return config, err
	}
	config.Scopes = append([]string{}, config.Scopes...)
	return config, nil
}

const oauthConfigColumns = `connection_id,account_epoch,provider,client_id,auth_endpoint,token_endpoint,identity_endpoint,redirect_uri,scopes_json,mode,has_client_secret,has_relay_secret,issuer,resource,issuer_parameter_required,updated_at`

func (s *Store) LoadOAuthConfig(ctx context.Context, connectionID string) (OAuthConfig, error) {
	config, err := scanOAuthConfig(s.db.QueryRowContext(ctx, `SELECT `+oauthConfigColumns+` FROM oauth_configs WHERE connection_id=?`, connectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return config, errors.New("oauth config not found")
	}
	return config, err
}

func (s *Store) ListOAuthConfigs(ctx context.Context) ([]OAuthConfig, error) {
	configs := make([]OAuthConfig, 0)
	rows, err := s.db.QueryContext(ctx, `SELECT `+oauthConfigColumns+` FROM oauth_configs ORDER BY connection_id`)
	if err != nil {
		return configs, err
	}
	defer rows.Close()
	for rows.Next() {
		config, scanErr := scanOAuthConfig(rows)
		if scanErr != nil {
			return configs, scanErr
		}
		configs = append(configs, config)
	}
	return configs, rows.Err()
}

func scanOAuthAttempt(row interface{ Scan(...any) error }) (OAuthAttempt, error) {
	var attempt OAuthAttempt
	var scopes string
	err := row.Scan(&attempt.AttemptID, &attempt.ConnectionID, &attempt.AccountEpoch, &attempt.Provider, &attempt.Mode, &attempt.ClientID, &attempt.AuthEndpoint, &attempt.TokenEndpoint, &attempt.IdentityEndpoint, &attempt.RedirectURI, &scopes, &attempt.CodeChallenge, &attempt.Issuer, &attempt.Resource, &attempt.IssuerParameterRequired, &attempt.Status, &attempt.ExpiresAt, &attempt.ConsumedAt, &attempt.CreatedAt)
	if err != nil {
		return attempt, err
	}
	attempt.Scopes = []string{}
	if err = json.Unmarshal([]byte(scopes), &attempt.Scopes); err != nil {
		return attempt, err
	}
	attempt.Scopes = append([]string{}, attempt.Scopes...)
	return attempt, nil
}

const oauthAttemptColumns = `attempt_id,connection_id,account_epoch,provider,mode,client_id,auth_endpoint,token_endpoint,identity_endpoint,redirect_uri,scopes_json,code_challenge,issuer,resource,issuer_parameter_required,status,expires_at,consumed_at,created_at`

func (s *Store) CreateOAuthAttempt(ctx context.Context, attempt OAuthAttempt, stateHash string, now int64) error {
	if attempt.AttemptID == "" || attempt.ConnectionID == "" || attempt.AccountEpoch == "" || !validProvider(attempt.Provider) || attempt.ClientID == "" || attempt.AuthEndpoint == "" || attempt.TokenEndpoint == "" || attempt.RedirectURI == "" || attempt.CodeChallenge == "" || len(stateHash) != 64 || attempt.ExpiresAt <= now {
		return errors.New("oauth attempt requires bound identity, client configuration, PKCE challenge, state digest, and future expiration")
	}
	if attempt.Mode != "loopback" && attempt.Mode != "relay" {
		return errors.New("oauth mode must be loopback or relay")
	}
	if attempt.Scopes == nil {
		return errors.New("oauth attempt scopes must be an explicit JSON slice")
	}
	if err := validateOAuthAuthorizationKind(attempt.Provider, attempt.Issuer, attempt.Resource, attempt.IdentityEndpoint, attempt.IssuerParameterRequired, false); err != nil {
		return err
	}
	scopes, err := json.Marshal(append([]string{}, attempt.Scopes...))
	if err != nil {
		return err
	}
	attempt.Status = "pending"
	attempt.CreatedAt = now
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var currentEpoch string
	err = tx.QueryRowContext(ctx, `SELECT account_epoch FROM connections WHERE connection_id=?`, attempt.ConnectionID).Scan(&currentEpoch)
	if errors.Is(err, sql.ErrNoRows) || currentEpoch != attempt.AccountEpoch {
		return errors.New("oauth attempt does not match the current connection epoch")
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO oauth_attempts(attempt_id,connection_id,account_epoch,provider,mode,client_id,auth_endpoint,token_endpoint,identity_endpoint,redirect_uri,scopes_json,code_challenge,issuer,resource,issuer_parameter_required,state_hash,status,expires_at,consumed_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?)`, attempt.AttemptID, attempt.ConnectionID, attempt.AccountEpoch, attempt.Provider, attempt.Mode, attempt.ClientID, attempt.AuthEndpoint, attempt.TokenEndpoint, attempt.IdentityEndpoint, attempt.RedirectURI, string(scopes), attempt.CodeChallenge, attempt.Issuer, attempt.Resource, attempt.IssuerParameterRequired, stateHash, attempt.Status, attempt.ExpiresAt, attempt.CreatedAt); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) InspectOAuthAttempt(ctx context.Context, attemptID string) (OAuthAttempt, error) {
	attempt, err := scanOAuthAttempt(s.db.QueryRowContext(ctx, `SELECT `+oauthAttemptColumns+` FROM oauth_attempts WHERE attempt_id=?`, attemptID))
	if errors.Is(err, sql.ErrNoRows) {
		return attempt, errors.New("oauth attempt not found")
	}
	return attempt, err
}

func (s *Store) ListOAuthAttempts(ctx context.Context, connectionID, accountEpoch string) ([]OAuthAttempt, error) {
	attempts := make([]OAuthAttempt, 0)
	query := `SELECT ` + oauthAttemptColumns + ` FROM oauth_attempts`
	args := []any{}
	if connectionID != "" {
		query += ` WHERE connection_id=?`
		args = append(args, connectionID)
		if accountEpoch != "" {
			query += ` AND account_epoch=?`
			args = append(args, accountEpoch)
		}
	}
	query += ` ORDER BY created_at,attempt_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return attempts, err
	}
	defer rows.Close()
	for rows.Next() {
		attempt, scanErr := scanOAuthAttempt(rows)
		if scanErr != nil {
			return attempts, scanErr
		}
		attempts = append(attempts, attempt)
	}
	return attempts, rows.Err()
}

func scanOAuthAttempts(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]OAuthAttempt, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	attempts := make([]OAuthAttempt, 0)
	for rows.Next() {
		attempt, scanErr := scanOAuthAttempt(rows)
		if scanErr != nil {
			return attempts, scanErr
		}
		attempts = append(attempts, attempt)
	}
	return attempts, rows.Err()
}

func (s *Store) InvalidatePendingOAuthAttempts(ctx context.Context, connectionID string) ([]OAuthAttempt, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	attempts, err := scanOAuthAttempts(ctx, tx, `SELECT `+oauthAttemptColumns+` FROM oauth_attempts WHERE connection_id=? AND status='pending'`, connectionID)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE oauth_attempts SET status='invalidated' WHERE connection_id=? AND status='pending'`, connectionID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return attempts, nil
}

func (s *Store) ExpireOAuthAttempts(ctx context.Context, now int64) ([]OAuthAttempt, error) {
	if now <= 0 {
		return nil, errors.New("current time is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	attempts, err := scanOAuthAttempts(ctx, tx, `SELECT `+oauthAttemptColumns+` FROM oauth_attempts WHERE status='pending' AND expires_at<=?`, now)
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE oauth_attempts SET status='expired' WHERE status='pending' AND expires_at<=?`, now); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return attempts, nil
}

func (s *Store) ConsumeOAuthAttempt(ctx context.Context, connectionID, accountEpoch, attemptID, stateHash string, now int64) error {
	if connectionID == "" || accountEpoch == "" || attemptID == "" || len(stateHash) != 64 || now <= 0 {
		return ErrOAuthCallbackRejected
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var storedHash, status, storedConnection, storedEpoch string
	var expires int64
	err = tx.QueryRowContext(ctx, `SELECT state_hash,status,connection_id,account_epoch,expires_at FROM oauth_attempts WHERE attempt_id=?`, attemptID).Scan(&storedHash, &status, &storedConnection, &storedEpoch, &expires)
	if err != nil {
		return ErrOAuthCallbackRejected
	}
	if storedConnection != connectionID || storedEpoch != accountEpoch || subtle.ConstantTimeCompare([]byte(storedHash), []byte(stateHash)) != 1 || status != "pending" {
		return ErrOAuthCallbackRejected
	}
	if expires <= now {
		_, _ = tx.ExecContext(ctx, `UPDATE oauth_attempts SET status='expired' WHERE attempt_id=? AND status='pending'`, attemptID)
		_ = tx.Commit()
		return ErrOAuthAttemptExpired
	}
	result, err := tx.ExecContext(ctx, `UPDATE oauth_attempts SET status='consumed',consumed_at=? WHERE attempt_id=? AND status='pending'`, now, attemptID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrOAuthCallbackRejected
	}
	return tx.Commit()
}
