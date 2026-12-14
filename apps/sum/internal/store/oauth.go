package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json/v2"
	"errors"
)

var ErrOAuthCallbackRejected = errors.New("oauth callback rejected: attempt, state, connection, or expiration did not match")

type OAuthConfig struct {
	ConnectionID    string   `json:"connection_id"`
	AccountEpoch    string   `json:"account_epoch"`
	Provider        string   `json:"provider"`
	ClientID        string   `json:"client_id"`
	AuthEndpoint    string   `json:"auth_endpoint"`
	TokenEndpoint   string   `json:"token_endpoint"`
	RedirectURI     string   `json:"redirect_uri"`
	Scopes          []string `json:"scopes"`
	Mode            string   `json:"mode"`
	HasClientSecret bool     `json:"has_client_secret,omitempty"`
	HasRelaySecret  bool     `json:"has_relay_secret,omitempty"`
	UpdatedAt       int64    `json:"updated_at"`
}

type OAuthAttempt struct {
	AttemptID     string `json:"attempt_id"`
	ConnectionID  string `json:"connection_id"`
	AccountEpoch  string `json:"account_epoch"`
	Provider      string `json:"provider"`
	Mode          string `json:"mode"`
	RedirectURI   string `json:"redirect_uri"`
	CodeChallenge string `json:"code_challenge"`
	Status        string `json:"status"`
	ExpiresAt     int64  `json:"expires_at"`
	ConsumedAt    int64  `json:"consumed_at,omitempty"`
	CreatedAt     int64  `json:"created_at"`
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
	return nil
}

func (s *Store) SaveOAuthConfig(ctx context.Context, config OAuthConfig, now int64) error {
	if err := validateOAuthConfig(config); err != nil {
		return err
	}
	scopes, err := json.Marshal(append([]string{}, config.Scopes...))
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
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
	if _, err = tx.ExecContext(ctx, `INSERT INTO oauth_configs(connection_id,account_epoch,provider,client_id,auth_endpoint,token_endpoint,redirect_uri,scopes_json,mode,has_client_secret,has_relay_secret,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(connection_id) DO UPDATE SET account_epoch=excluded.account_epoch,provider=excluded.provider,client_id=excluded.client_id,auth_endpoint=excluded.auth_endpoint,token_endpoint=excluded.token_endpoint,redirect_uri=excluded.redirect_uri,scopes_json=excluded.scopes_json,mode=excluded.mode,has_client_secret=excluded.has_client_secret,has_relay_secret=excluded.has_relay_secret,updated_at=excluded.updated_at`, config.ConnectionID, config.AccountEpoch, config.Provider, config.ClientID, config.AuthEndpoint, config.TokenEndpoint, config.RedirectURI, string(scopes), config.Mode, config.HasClientSecret, config.HasRelaySecret, now); err != nil {
		return err
	}
	return tx.Commit()
}

func scanOAuthConfig(row interface{ Scan(...any) error }) (OAuthConfig, error) {
	var config OAuthConfig
	var scopes string
	err := row.Scan(&config.ConnectionID, &config.AccountEpoch, &config.Provider, &config.ClientID, &config.AuthEndpoint, &config.TokenEndpoint, &config.RedirectURI, &scopes, &config.Mode, &config.HasClientSecret, &config.HasRelaySecret, &config.UpdatedAt)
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

const oauthConfigColumns = `connection_id,account_epoch,provider,client_id,auth_endpoint,token_endpoint,redirect_uri,scopes_json,mode,has_client_secret,has_relay_secret,updated_at`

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

func (s *Store) CreateOAuthAttempt(ctx context.Context, attempt OAuthAttempt, stateHash string, now int64) error {
	if attempt.AttemptID == "" || attempt.ConnectionID == "" || attempt.AccountEpoch == "" || !validProvider(attempt.Provider) || attempt.RedirectURI == "" || attempt.CodeChallenge == "" || len(stateHash) != 64 || attempt.ExpiresAt <= now {
		return errors.New("oauth attempt requires bound identity, PKCE challenge, state digest, and future expiration")
	}
	if attempt.Mode != "loopback" && attempt.Mode != "relay" {
		return errors.New("oauth mode must be loopback or relay")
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
	if _, err = tx.ExecContext(ctx, `INSERT INTO oauth_attempts(attempt_id,connection_id,account_epoch,provider,mode,redirect_uri,code_challenge,state_hash,status,expires_at,consumed_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,0,?)`, attempt.AttemptID, attempt.ConnectionID, attempt.AccountEpoch, attempt.Provider, attempt.Mode, attempt.RedirectURI, attempt.CodeChallenge, stateHash, attempt.Status, attempt.ExpiresAt, attempt.CreatedAt); err != nil {
		return err
	}
	return tx.Commit()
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
		return ErrOAuthCallbackRejected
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
