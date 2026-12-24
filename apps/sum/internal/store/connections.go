package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"uuid"
)

const (
	ConnectionActive         = "active"
	ConnectionPaused         = "paused"
	ConnectionExpired        = "expired"
	ConnectionLocked         = "locked"
	ConnectionUnavailable    = "unavailable"
	ConnectionReauthRequired = "reauth_required"
	ConnectionRemoved        = "removed"
)

var providerActions = map[string][]string{
	"notion": {"notion.search", "notion.read_page", "notion.update_page", "notion.append_brief"},
	"google": {"google.drive.search", "google.docs.read"},
	"github": {"github.repo.read", "github.ci.list_runs", "github.pr.read"},
}

var providerEvents = map[string][]string{
	"notion": {},
	"google": {},
	"github": {"github.ci.failure"},
}

type Connection struct {
	ConnectionID      string   `json:"connection_id"`
	Provider          string   `json:"provider"`
	Status            string   `json:"status"`
	AccountID         string   `json:"account_id"`
	AccountLabel      string   `json:"account_label"`
	WorkspaceID       string   `json:"workspace_id,omitempty"`
	WorkspaceLabel    string   `json:"workspace_label,omitempty"`
	ServerURL         string   `json:"server_url,omitempty"`
	AccountEpoch      string   `json:"account_epoch"`
	HealthState       string   `json:"health_state"`
	HealthReason      string   `json:"health_reason,omitempty"`
	CheckedAt         int64    `json:"checked_at,omitempty"`
	SupportedActions  []string `json:"supported_actions"`
	EventCapabilities []string `json:"event_capabilities"`
	CreatedAt         int64    `json:"created_at"`
	UpdatedAt         int64    `json:"updated_at"`
	RemovedAt         int64    `json:"removed_at,omitempty"`
}

type ConnectionSpec struct {
	Provider          string   `json:"provider"`
	AccountID         string   `json:"account_id"`
	AccountLabel      string   `json:"account_label"`
	WorkspaceID       string   `json:"workspace_id,omitempty"`
	WorkspaceLabel    string   `json:"workspace_label,omitempty"`
	ServerURL         string   `json:"server_url,omitempty"`
	SupportedActions  []string `json:"supported_actions"`
	EventCapabilities []string `json:"event_capabilities"`
}

type TargetScope struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
	PageID      string `json:"page_id,omitempty"`
	ParentID    string `json:"parent_id,omitempty"`
	DocumentID  string `json:"document_id,omitempty"`
	FolderID    string `json:"folder_id,omitempty"`
	Owner       string `json:"owner,omitempty"`
	Repo        string `json:"repo,omitempty"`
}

type ConnectionGrant struct {
	GrantID              string      `json:"grant_id"`
	ConnectionID         string      `json:"connection_id"`
	AccountEpoch         string      `json:"account_epoch"`
	ActionID             string      `json:"action_id"`
	TargetScope          TargetScope `json:"target_scope"`
	GrantKind            string      `json:"grant_kind"`
	TaskID               int64       `json:"task_id,omitempty"`
	AttemptID            int64       `json:"attempt_id,omitempty"`
	GrantedBy            string      `json:"granted_by"`
	OriginatingAuthority string      `json:"originating_authority"`
	ExpiresAt            int64       `json:"expires_at,omitempty"`
	RevokedAt            int64       `json:"revoked_at,omitempty"`
	CreatedAt            int64       `json:"created_at"`
}

type GrantSpec struct {
	ConnectionID         string      `json:"connection_id"`
	AccountEpoch         string      `json:"account_epoch"`
	ActionID             string      `json:"action_id"`
	TargetScope          TargetScope `json:"target_scope"`
	GrantKind            string      `json:"grant_kind"`
	TaskID               int64       `json:"task_id,omitempty"`
	AttemptID            int64       `json:"attempt_id,omitempty"`
	GrantedBy            string      `json:"granted_by"`
	OriginatingAuthority string      `json:"originating_authority"`
	ExpiresAt            int64       `json:"expires_at,omitempty"`
}

func validProvider(provider string) bool {
	_, ok := providerActions[provider]
	return ok
}

// HostedMCPProvider reports whether a provider's connection is a hosted MCP
// server that authorizes clients through the MCP authorization flow: OAuth
// discovered from the server itself, a dynamically registered public client,
// and resource-bound tokens. Such connections never take operator-supplied
// OAuth endpoints or client credentials.
func HostedMCPProvider(provider string) bool {
	return provider == "notion"
}

func ValidActions(provider string) []string {
	return append([]string{}, providerActions[provider]...)
}

func validConnectionStatus(status string) bool {
	switch status {
	case ConnectionActive, ConnectionPaused, ConnectionExpired, ConnectionLocked, ConnectionUnavailable, ConnectionReauthRequired, ConnectionRemoved:
		return true
	default:
		return false
	}
}

func nonNilStrings(values []string) []string {
	return append([]string{}, values...)
}

func ValidateServerURL(serverURL string) error {
	parsed, err := url.Parse(serverURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return errors.New("connection server URL must be a valid HTTP or HTTPS endpoint")
	}
	host := parsed.Hostname()
	if parsed.Scheme == "http" && host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return errors.New("connection server URL must use HTTPS outside loopback")
	}
	return nil
}

func validateCatalog(spec ConnectionSpec) error {
	if !validProvider(spec.Provider) {
		return errors.New("connection provider must be notion, google, or github")
	}
	if spec.AccountLabel == "" {
		return errors.New("verified account id and label are required")
	}
	if HostedMCPProvider(spec.Provider) {
		// A hosted MCP connection either names the member and workspace up
		// front, or names neither and binds them once the operator confirms
		// the identity the first authorization returns.
		if (spec.AccountID == "") != (spec.WorkspaceID == "") {
			return errors.New("a hosted MCP connection names both its account id and workspace id, or neither so they are confirmed at its first authorization")
		}
	} else if spec.AccountID == "" {
		return errors.New("verified account id and label are required")
	}
	if len(spec.SupportedActions) == 0 || spec.SupportedActions == nil {
		return errors.New("supported actions must be an explicit non-empty catalog")
	}
	if spec.EventCapabilities == nil {
		return errors.New("event capabilities must be an explicit JSON slice")
	}
	if err := ValidateServerURL(spec.ServerURL); err != nil {
		return err
	}
	allowed := providerActions[spec.Provider]
	for _, action := range spec.SupportedActions {
		if !slices.Contains(allowed, action) {
			return fmt.Errorf("unsupported %s action %q", spec.Provider, action)
		}
	}
	events := providerEvents[spec.Provider]
	for _, capability := range spec.EventCapabilities {
		if !slices.Contains(events, capability) {
			return fmt.Errorf("unsupported %s event capability %q", spec.Provider, capability)
		}
	}
	return nil
}

func scopeJSON(scope TargetScope) (string, error) {
	body, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func scanScope(text string) (TargetScope, error) {
	var scope TargetScope
	if text == "" {
		return scope, errors.New("target scope is missing")
	}
	err := json.Unmarshal([]byte(text), &scope)
	return scope, err
}

func ScopeEmpty(scope TargetScope) bool {
	return scope == TargetScope{}
}

func safeTargetIdentifier(value string) bool {
	for index := 0; index < len(value); index++ {
		char := value[index]
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-' || char == '_' || char == '.' || char == '~' {
			continue
		}
		return false
	}
	return true
}

func ValidateTargetScope(provider string, scope TargetScope) error {
	count := 0
	for _, value := range []string{scope.WorkspaceID, scope.PageID, scope.ParentID, scope.DocumentID, scope.FolderID, scope.Owner, scope.Repo} {
		if strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n") || !safeTargetIdentifier(value) {
			return errors.New("target scope contains an unsafe identifier")
		}
		if value != "" {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	switch provider {
	case "notion":
		if scope.DocumentID != "" || scope.FolderID != "" || scope.Owner != "" || scope.Repo != "" {
			return errors.New("notion target scope may contain only workspace, page, or parent identifiers")
		}
	case "google":
		if scope.WorkspaceID != "" || scope.PageID != "" || scope.ParentID != "" || scope.Owner != "" || scope.Repo != "" {
			return errors.New("google target scope may contain only document or folder identifiers")
		}
	case "github":
		if scope.WorkspaceID != "" || scope.PageID != "" || scope.ParentID != "" || scope.DocumentID != "" || scope.FolderID != "" {
			return errors.New("github target scope may contain only owner and repo")
		}
		if (scope.Owner == "") != (scope.Repo == "") {
			return errors.New("github target scope requires owner and repo together")
		}
	}
	return nil
}

func TargetScopeCovers(provider string, grantScope, requestScope TargetScope) bool {
	if ScopeEmpty(grantScope) {
		return true
	}
	if grantScope == requestScope {
		return true
	}
	switch provider {
	case "notion":
		if grantScope.WorkspaceID != "" && grantScope.PageID == "" && grantScope.ParentID == "" && grantScope.WorkspaceID == requestScope.WorkspaceID {
			return true
		}
		return grantScope.ParentID != "" && grantScope.WorkspaceID == "" && grantScope.PageID == "" && grantScope.ParentID == requestScope.ParentID
	case "google":
		return grantScope.FolderID != "" && grantScope.DocumentID == "" && grantScope.FolderID == requestScope.FolderID && requestScope.DocumentID == ""
	default:
		return false
	}
}

func scanConnection(row interface{ Scan(...any) error }) (Connection, error) {
	var c Connection
	var actions, events string
	err := row.Scan(&c.ConnectionID, &c.Provider, &c.Status, &c.AccountID, &c.AccountLabel, &c.WorkspaceID, &c.WorkspaceLabel, &c.ServerURL, &c.AccountEpoch, &c.HealthState, &c.HealthReason, &c.CheckedAt, &actions, &events, &c.CreatedAt, &c.UpdatedAt, &c.RemovedAt)
	if err != nil {
		return c, err
	}
	c.SupportedActions = []string{}
	c.EventCapabilities = []string{}
	if err = json.Unmarshal([]byte(actions), &c.SupportedActions); err != nil {
		return c, err
	}
	if err = json.Unmarshal([]byte(events), &c.EventCapabilities); err != nil {
		return c, err
	}
	c.SupportedActions = nonNilStrings(c.SupportedActions)
	c.EventCapabilities = nonNilStrings(c.EventCapabilities)
	return c, nil
}

const connectionColumns = `connection_id,provider,status,account_id,account_label,workspace_id,workspace_label,server_url,account_epoch,health_state,health_reason,checked_at,supported_actions_json,event_capabilities_json,created_at,updated_at,removed_at`

func appendGlobalUpdate(ctx context.Context, tx *sql.Tx, kind string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO updates(space_id,sequence,kind) SELECT spaces.id,COALESCE((SELECT MAX(updates.sequence) FROM updates WHERE updates.space_id=spaces.id),0)+1,? FROM spaces`, kind)
	return err
}

func (s *Store) RegisterConnection(ctx context.Context, spec ConnectionSpec, now int64) (Connection, error) {
	var c Connection
	if err := validateCatalog(spec); err != nil {
		return c, err
	}
	if now <= 0 {
		return c, errors.New("current time is required")
	}
	actions, err := json.Marshal(nonNilStrings(spec.SupportedActions))
	if err != nil {
		return c, err
	}
	events, err := json.Marshal(nonNilStrings(spec.EventCapabilities))
	if err != nil {
		return c, err
	}
	c = Connection{
		ConnectionID: "cn_" + uuid.NewV7().String(), Provider: spec.Provider, Status: ConnectionActive,
		AccountID: spec.AccountID, AccountLabel: spec.AccountLabel, WorkspaceID: spec.WorkspaceID, WorkspaceLabel: spec.WorkspaceLabel,
		ServerURL: spec.ServerURL, AccountEpoch: "ae_" + uuid.NewV7().String(), HealthState: "unavailable", HealthReason: "credential has not been established",
		CheckedAt: now, SupportedActions: nonNilStrings(spec.SupportedActions), EventCapabilities: nonNilStrings(spec.EventCapabilities),
		CreatedAt: now, UpdatedAt: now,
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO connections(`+connectionColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0)`, c.ConnectionID, c.Provider, c.Status, c.AccountID, c.AccountLabel, c.WorkspaceID, c.WorkspaceLabel, c.ServerURL, c.AccountEpoch, c.HealthState, c.HealthReason, c.CheckedAt, string(actions), string(events), c.CreatedAt, c.UpdatedAt); err != nil {
		return c, err
	}
	if err = appendGlobalUpdate(ctx, tx, "connections"); err != nil {
		return c, err
	}
	return c, tx.Commit()
}

func (s *Store) InspectConnection(ctx context.Context, connectionID string) (Connection, error) {
	connection, err := scanConnection(s.db.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE connection_id=?`, connectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return connection, errors.New("connection not found")
	}
	return connection, err
}

// ConnectionIdentity is the member and workspace a hosted MCP authorization
// returned, bound to a connection registered without them only after the
// operator confirms it.
type ConnectionIdentity struct {
	AccountID     string `json:"account_id"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name,omitempty"`
}

// Identity binding states a hosted MCP authorization reports for a connection
// registered without its member and workspace.
const (
	// IdentityBindingPending: the authorization returned an identity that the
	// operator has not yet confirmed; nothing is stored.
	IdentityBindingPending = "pending"
	// IdentityBindingBound: the connection now holds the confirmed identity.
	IdentityBindingBound = "bound"
	// IdentityBindingDeclined: the operator refused it; the credential was
	// discarded and the connection stays unbound.
	IdentityBindingDeclined = "declined"
)

// IdentityBinding reports the identity a hosted MCP authorization returned
// for an unbound connection, and what became of it. It is shown only to the
// operator who completes the authorization.
type IdentityBinding struct {
	ConnectionIdentity
	State string `json:"state"`
}

// ConnectionUnbound reports whether a hosted MCP connection still waits for
// its first authorization to name its member and workspace.
func ConnectionUnbound(connection Connection) bool {
	return HostedMCPProvider(connection.Provider) && connection.AccountID == "" && connection.WorkspaceID == ""
}

func (s *Store) ActivateConnectionForEpoch(ctx context.Context, connectionID, accountEpoch, reason string, now int64) error {
	return s.activateConnection(ctx, connectionID, accountEpoch, nil, nil, reason, now)
}

// ActivateAuthorizedConnection activates the credential a completed
// authorization produced. In one transaction it records the config that
// credential was issued under, so refreshes use that client and token
// endpoint, and, for an unbound hosted MCP connection, binds the confirmed
// identity. It fails without change if the connection was bound, replaced,
// or removed in the meantime. An empty workspace label takes the returned
// workspace name.
func (s *Store) ActivateAuthorizedConnection(ctx context.Context, connectionID, accountEpoch string, authorized OAuthConfig, bind *ConnectionIdentity, reason string, now int64) error {
	if authorized.ConnectionID != connectionID || authorized.AccountEpoch != accountEpoch {
		return errors.New("authorized oauth config does not belong to the activated connection epoch")
	}
	if bind != nil && (bind.AccountID == "" || bind.WorkspaceID == "") {
		return errors.New("connection binding requires the returned account and workspace ids")
	}
	return s.activateConnection(ctx, connectionID, accountEpoch, &authorized, bind, reason, now)
}

func (s *Store) activateConnection(ctx context.Context, connectionID, accountEpoch string, authorized *OAuthConfig, bind *ConnectionIdentity, reason string, now int64) error {
	if connectionID == "" || accountEpoch == "" || now <= 0 {
		return errors.New("connection activation requires exact identity and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if bind != nil {
		bound, bindErr := tx.ExecContext(ctx, `UPDATE connections SET account_id=?,workspace_id=?,workspace_label=CASE WHEN workspace_label='' THEN ? ELSE workspace_label END,updated_at=? WHERE connection_id=? AND account_epoch=? AND account_id='' AND workspace_id='' AND status IN ('active','expired','reauth_required','unavailable')`, bind.AccountID, bind.WorkspaceID, bind.WorkspaceName, now, connectionID, accountEpoch)
		if bindErr != nil {
			return bindErr
		}
		if affected, affectedErr := bound.RowsAffected(); affectedErr != nil || affected != 1 {
			if affectedErr != nil {
				return affectedErr
			}
			return errors.New("connection identity was bound, replaced, or removed before the returned identity was confirmed")
		}
	}
	// No credential activates a connection that names no account: an unbound
	// hosted MCP connection activates only through a confirmed binding above.
	result, err := tx.ExecContext(ctx, `UPDATE connections SET status='active',health_state='ready',health_reason=?,checked_at=?,updated_at=? WHERE connection_id=? AND account_epoch=? AND account_id!='' AND status IN ('active','expired','reauth_required','unavailable')`, reason, now, now, connectionID, accountEpoch)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		var status, epoch, accountID string
		inspectErr := tx.QueryRowContext(ctx, `SELECT status,account_epoch,account_id FROM connections WHERE connection_id=?`, connectionID).Scan(&status, &epoch, &accountID)
		if errors.Is(inspectErr, sql.ErrNoRows) {
			return errors.New("connection not found")
		}
		if inspectErr != nil {
			return inspectErr
		}
		if epoch != accountEpoch {
			return errors.New("connection identity changed before oauth credential activation")
		}
		if status == ConnectionRemoved {
			return errors.New("connection was removed before oauth credential activation")
		}
		if accountID == "" {
			return errors.New("connection names no confirmed account, so it cannot activate an oauth credential")
		}
		return errors.New("connection cannot activate an oauth credential in its current state")
	}
	if authorized != nil {
		if err = saveOAuthConfigTx(ctx, tx, *authorized, now); err != nil {
			return err
		}
	}
	if err = appendGlobalUpdate(ctx, tx, "connections"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListConnections(ctx context.Context) ([]Connection, error) {
	connections := make([]Connection, 0)
	rows, err := s.db.QueryContext(ctx, `SELECT `+connectionColumns+` FROM connections ORDER BY created_at,connection_id`)
	if err != nil {
		return connections, err
	}
	defer rows.Close()
	for rows.Next() {
		c, scanErr := scanConnection(rows)
		if scanErr != nil {
			return connections, scanErr
		}
		connections = append(connections, c)
	}
	return connections, rows.Err()
}

func (s *Store) UpdateConnectionHealth(ctx context.Context, connectionID, state, reason string, checkedAt int64) (Connection, error) {
	if state == "" || checkedAt <= 0 {
		return Connection{}, errors.New("health state and check time are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Connection{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE connections SET health_state=?,health_reason=?,checked_at=?,updated_at=? WHERE connection_id=? AND status!='removed'`, state, reason, checkedAt, checkedAt, connectionID)
	if err != nil {
		return Connection{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Connection{}, err
	}
	if affected != 1 {
		return Connection{}, errors.New("connection not found")
	}
	if err = appendGlobalUpdate(ctx, tx, "connections"); err != nil {
		return Connection{}, err
	}
	if err = tx.Commit(); err != nil {
		return Connection{}, err
	}
	return s.InspectConnection(ctx, connectionID)
}

func (s *Store) SetConnectionStatus(ctx context.Context, connectionID, status, reason string, now int64) (Connection, error) {
	if !validConnectionStatus(status) || status == ConnectionRemoved || now <= 0 {
		return Connection{}, errors.New("valid non-removed connection status and time are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Connection{}, err
	}
	defer tx.Rollback()
	var current string
	var epoch string
	var currentHealth string
	err = tx.QueryRowContext(ctx, `SELECT status,account_epoch,health_state FROM connections WHERE connection_id=?`, connectionID).Scan(&current, &epoch, &currentHealth)
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, errors.New("connection not found")
	}
	if err != nil {
		return Connection{}, err
	}
	if current == ConnectionRemoved {
		return Connection{}, errors.New("removed connections cannot change state")
	}
	healthState := status
	if status == ConnectionActive {
		healthState = currentHealth
	} else if status == ConnectionPaused {
		healthState = currentHealth
	}
	if _, err = tx.ExecContext(ctx, `UPDATE connections SET status=?,health_state=?,health_reason=?,checked_at=?,updated_at=? WHERE connection_id=?`, status, healthState, reason, now, now, connectionID); err != nil {
		return Connection{}, err
	}
	if err = bumpEventCursorGenerationTx(ctx, tx, connectionID, now); err != nil {
		return Connection{}, err
	}
	if status == ConnectionExpired || status == ConnectionLocked || status == ConnectionUnavailable || status == ConnectionReauthRequired {
		if _, err = tx.ExecContext(ctx, `UPDATE provider_questions SET state='invalidated',updated_at=? WHERE connection_id=? AND account_epoch=? AND state IN ('pending','settling','uncertain')`, now, connectionID, epoch); err != nil {
			return Connection{}, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE action_intents SET state='uncertain',error_text='connection credential state changed before the write outcome was persisted',updated_at=? WHERE connection_id=? AND account_epoch=? AND state='pending'`, now, connectionID, epoch); err != nil {
			return Connection{}, err
		}
	}
	if err = appendGlobalUpdate(ctx, tx, "connections"); err != nil {
		return Connection{}, err
	}
	if err = tx.Commit(); err != nil {
		return Connection{}, err
	}
	return s.InspectConnection(ctx, connectionID)
}

func (s *Store) PauseConnection(ctx context.Context, connectionID string, now int64) (Connection, error) {
	c, err := s.InspectConnection(ctx, connectionID)
	if err != nil {
		return c, err
	}
	if c.Status != ConnectionActive {
		return c, errors.New("only an active connection can pause")
	}
	return s.SetConnectionStatus(ctx, connectionID, ConnectionPaused, "paused by local authority", now)
}

func (s *Store) ResumeConnection(ctx context.Context, connectionID string, now int64) (Connection, error) {
	c, err := s.InspectConnection(ctx, connectionID)
	if err != nil {
		return c, err
	}
	if c.Status != ConnectionPaused {
		return c, errors.New("only a paused connection can resume")
	}
	return s.SetConnectionStatus(ctx, connectionID, ConnectionActive, "resumed by local authority", now)
}

func (s *Store) RemoveConnection(ctx context.Context, connectionID string, now int64) (Connection, error) {
	if now <= 0 {
		return Connection{}, errors.New("current time is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Connection{}, err
	}
	defer tx.Rollback()
	var status, epoch string
	err = tx.QueryRowContext(ctx, `SELECT status,account_epoch FROM connections WHERE connection_id=?`, connectionID).Scan(&status, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, errors.New("connection not found")
	}
	if err != nil {
		return Connection{}, err
	}
	if status != ConnectionRemoved {
		if _, err = tx.ExecContext(ctx, `UPDATE connections SET status='removed',health_state='removed',health_reason='removed by local authority',checked_at=?,updated_at=?,removed_at=? WHERE connection_id=?`, now, now, now, connectionID); err != nil {
			return Connection{}, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE connection_grants SET revoked_at=? WHERE connection_id=? AND revoked_at=0`, now, connectionID); err != nil {
			return Connection{}, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE provider_questions SET state='invalidated',updated_at=? WHERE connection_id=? AND state IN ('pending','settling','uncertain')`, now, connectionID); err != nil {
			return Connection{}, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE action_intents SET state='uncertain',error_text='connection was removed before the write outcome was persisted',updated_at=? WHERE connection_id=? AND state='pending'`, now, connectionID); err != nil {
			return Connection{}, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE oauth_attempts SET status='invalidated' WHERE connection_id=? AND status='pending'`, connectionID); err != nil {
			return Connection{}, err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM oauth_configs WHERE connection_id=?`, connectionID); err != nil {
			return Connection{}, err
		}
		if err = pauseEventRoutinesForConnectionTx(ctx, tx, connectionID, "event connection was removed", now); err != nil {
			return Connection{}, err
		}
		if err = appendGlobalUpdate(ctx, tx, "connections"); err != nil {
			return Connection{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return Connection{}, err
	}
	return s.InspectConnection(ctx, connectionID)
}

func (s *Store) ReplaceConnectionAccount(ctx context.Context, connectionID string, spec ConnectionSpec, now int64) (Connection, error) {
	if err := validateCatalog(spec); err != nil {
		return Connection{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Connection{}, err
	}
	defer tx.Rollback()
	var oldEpoch, provider, status string
	err = tx.QueryRowContext(ctx, `SELECT account_epoch,provider,status FROM connections WHERE connection_id=?`, connectionID).Scan(&oldEpoch, &provider, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return Connection{}, errors.New("connection not found")
	}
	if err != nil {
		return Connection{}, err
	}
	if provider != spec.Provider {
		return Connection{}, errors.New("connection replacement cannot change provider")
	}
	if status == ConnectionRemoved {
		return Connection{}, errors.New("removed connections cannot be replaced")
	}
	newEpoch := "ae_" + uuid.NewV7().String()
	actions, err := json.Marshal(nonNilStrings(spec.SupportedActions))
	if err != nil {
		return Connection{}, err
	}
	events, err := json.Marshal(nonNilStrings(spec.EventCapabilities))
	if err != nil {
		return Connection{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE connections SET account_id=?,account_label=?,workspace_id=?,workspace_label=?,server_url=?,account_epoch=?,status='reauth_required',health_state='reauth_required',health_reason='account or server identity replaced',checked_at=?,supported_actions_json=?,event_capabilities_json=?,updated_at=? WHERE connection_id=?`, spec.AccountID, spec.AccountLabel, spec.WorkspaceID, spec.WorkspaceLabel, spec.ServerURL, newEpoch, now, string(actions), string(events), now, connectionID); err != nil {
		return Connection{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE connection_grants SET revoked_at=? WHERE connection_id=? AND account_epoch=? AND revoked_at=0`, now, connectionID, oldEpoch); err != nil {
		return Connection{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE provider_questions SET state='invalidated',updated_at=? WHERE connection_id=? AND account_epoch=? AND state IN ('pending','settling','uncertain')`, now, connectionID, oldEpoch); err != nil {
		return Connection{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE action_intents SET state='uncertain',error_text='connection identity changed before the write outcome was persisted',updated_at=? WHERE connection_id=? AND account_epoch=? AND state='pending'`, now, connectionID, oldEpoch); err != nil {
		return Connection{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE oauth_attempts SET status='invalidated' WHERE connection_id=? AND account_epoch=? AND status='pending'`, connectionID, oldEpoch); err != nil {
		return Connection{}, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM oauth_configs WHERE connection_id=? AND account_epoch=?`, connectionID, oldEpoch); err != nil {
		return Connection{}, err
	}
	if err = pauseEventRoutinesForConnectionTx(ctx, tx, connectionID, "event connection account or server identity changed", now); err != nil {
		return Connection{}, err
	}
	if err = appendGlobalUpdate(ctx, tx, "connections"); err != nil {
		return Connection{}, err
	}
	if err = tx.Commit(); err != nil {
		return Connection{}, err
	}
	return s.InspectConnection(ctx, connectionID)
}

func scanGrant(row interface{ Scan(...any) error }) (ConnectionGrant, error) {
	var g ConnectionGrant
	var scope string
	err := row.Scan(&g.GrantID, &g.ConnectionID, &g.AccountEpoch, &g.ActionID, &scope, &g.GrantKind, &g.TaskID, &g.AttemptID, &g.GrantedBy, &g.OriginatingAuthority, &g.ExpiresAt, &g.RevokedAt, &g.CreatedAt)
	if err != nil {
		return g, err
	}
	g.TargetScope, err = scanScope(scope)
	return g, err
}

const grantColumns = `grant_id,connection_id,account_epoch,action_id,target_scope_json,grant_kind,task_id,attempt_id,granted_by,originating_authority,expires_at,revoked_at,created_at`

func validateGrantSpec(spec GrantSpec) error {
	if spec.ConnectionID == "" || spec.AccountEpoch == "" || spec.ActionID == "" || spec.GrantedBy == "" || spec.OriginatingAuthority == "" {
		return errors.New("grant requires connection, epoch, action, grantor, and originating authority")
	}
	switch spec.GrantKind {
	case "standing":
		if spec.TaskID != 0 || spec.AttemptID != 0 {
			return errors.New("standing grants cannot bind a task or attempt")
		}
	case "task":
		if spec.TaskID <= 0 || spec.AttemptID <= 0 {
			return errors.New("task grants require exact task and attempt ids")
		}
	default:
		return errors.New("grant kind must be standing or task")
	}
	if spec.ExpiresAt < 0 {
		return errors.New("grant expiration cannot be negative")
	}
	return nil
}

func (s *Store) GrantConnection(ctx context.Context, spec GrantSpec, now int64) (ConnectionGrant, error) {
	var grant ConnectionGrant
	if err := validateGrantSpec(spec); err != nil {
		return grant, err
	}
	if now <= 0 {
		return grant, errors.New("current time is required")
	}
	scope, err := scopeJSON(spec.TargetScope)
	if err != nil {
		return grant, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return grant, err
	}
	defer tx.Rollback()
	c, err := scanConnection(tx.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE connection_id=?`, spec.ConnectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return grant, errors.New("connection not found")
	}
	if err != nil {
		return grant, err
	}
	if c.Status == ConnectionRemoved || c.AccountEpoch != spec.AccountEpoch {
		return grant, errors.New("grant does not match the current connection epoch")
	}
	if !slices.Contains(c.SupportedActions, spec.ActionID) {
		return grant, errors.New("grant action is not in the connection catalog")
	}
	if err = ValidateTargetScope(c.Provider, spec.TargetScope); err != nil {
		return grant, err
	}
	grant = ConnectionGrant{GrantID: "cg_" + uuid.NewV7().String(), ConnectionID: spec.ConnectionID, AccountEpoch: spec.AccountEpoch, ActionID: spec.ActionID, TargetScope: spec.TargetScope, GrantKind: spec.GrantKind, TaskID: spec.TaskID, AttemptID: spec.AttemptID, GrantedBy: spec.GrantedBy, OriginatingAuthority: spec.OriginatingAuthority, ExpiresAt: spec.ExpiresAt, CreatedAt: now}
	if _, err = tx.ExecContext(ctx, `INSERT INTO connection_grants(`+grantColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,0,?)`, grant.GrantID, grant.ConnectionID, grant.AccountEpoch, grant.ActionID, scope, grant.GrantKind, grant.TaskID, grant.AttemptID, grant.GrantedBy, grant.OriginatingAuthority, grant.ExpiresAt, grant.CreatedAt); err != nil {
		return grant, err
	}
	if err = appendGlobalUpdate(ctx, tx, "connections"); err != nil {
		return grant, err
	}
	return grant, tx.Commit()
}

func (s *Store) RevokeConnectionGrant(ctx context.Context, grantID string, now int64) (ConnectionGrant, error) {
	if now <= 0 {
		return ConnectionGrant{}, errors.New("current time is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ConnectionGrant{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE connection_grants SET revoked_at=? WHERE grant_id=? AND revoked_at=0`, now, grantID)
	if err != nil {
		return ConnectionGrant{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return ConnectionGrant{}, err
	}
	if affected == 0 {
		var revoked int64
		err = tx.QueryRowContext(ctx, `SELECT revoked_at FROM connection_grants WHERE grant_id=?`, grantID).Scan(&revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return ConnectionGrant{}, errors.New("connection grant not found")
		}
		if err != nil {
			return ConnectionGrant{}, err
		}
	} else if err = appendGlobalUpdate(ctx, tx, "connections"); err != nil {
		return ConnectionGrant{}, err
	}
	if err = tx.Commit(); err != nil {
		return ConnectionGrant{}, err
	}
	return s.InspectConnectionGrant(ctx, grantID)
}

func (s *Store) InspectConnectionGrant(ctx context.Context, grantID string) (ConnectionGrant, error) {
	return scanGrant(s.db.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM connection_grants WHERE grant_id=?`, grantID))
}

func (s *Store) ListConnectionGrants(ctx context.Context, connectionID string) ([]ConnectionGrant, error) {
	grants := make([]ConnectionGrant, 0)
	query := `SELECT ` + grantColumns + ` FROM connection_grants`
	args := []any{}
	if connectionID != "" {
		query += ` WHERE connection_id=?`
		args = append(args, connectionID)
	}
	query += ` ORDER BY created_at,grant_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return grants, err
	}
	defer rows.Close()
	for rows.Next() {
		grant, scanErr := scanGrant(rows)
		if scanErr != nil {
			return grants, scanErr
		}
		grants = append(grants, grant)
	}
	return grants, rows.Err()
}
