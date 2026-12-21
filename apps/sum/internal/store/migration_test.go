package store

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
)

func TestApprovedFailedMigrationRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "thread.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = migrate(db, initialSchema+"\nCREATE TABLE spaces (id INTEGER);"); err == nil {
		t.Fatal("migration unexpectedly succeeded after the initial schema")
	}
	var version, spaces int
	if err = db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='spaces'`).Scan(&spaces); err != nil {
		t.Fatal(err)
	}
	if version != 0 || spaces != 0 {
		t.Fatalf("partial migration left version=%d spaces=%d", version, spaces)
	}
}

func writeSchemaFixture(t *testing.T, path string, schemas ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range schemas {
		if _, err = db.Exec(schema); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	return db
}

func requireTableColumn(t *testing.T, db *sql.DB, table, column string) {
	t.Helper()
	var present int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, table, column).Scan(&present); err != nil || present != 1 {
		t.Fatalf("%s column %s count=%d err=%v", table, column, present, err)
	}
}

func requireEpochScopedProviderQuestionIndex(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.Query(`PRAGMA index_list('provider_questions')`)
	if err != nil {
		t.Fatal(err)
	}
	indexes := make([]string, 0)
	for rows.Next() {
		var sequence, unique, partial int
		var name, origin string
		if scanErr := rows.Scan(&sequence, &name, &unique, &origin, &partial); scanErr != nil {
			rows.Close()
			t.Fatal(scanErr)
		}
		if unique != 0 {
			indexes = append(indexes, name)
		}
	}
	if err = rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"connection_id", "account_epoch", "provider_request_id", "provider_request_version"}
	for _, index := range indexes {
		columnRows, queryErr := db.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
		if queryErr != nil {
			t.Fatal(queryErr)
		}
		columns := make([]string, 0)
		for columnRows.Next() {
			var column string
			if scanErr := columnRows.Scan(&column); scanErr != nil {
				columnRows.Close()
				t.Fatal(scanErr)
			}
			columns = append(columns, column)
		}
		if closeErr := columnRows.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err = columnRows.Err(); err != nil {
			t.Fatal(err)
		}
		if slices.Equal(columns, want) {
			return
		}
	}
	t.Fatalf("provider questions lack the epoch-scoped unique index; indexes=%v", indexes)
}

func requireConnectionRepairSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || int64(version) != SchemaVersion {
		t.Fatalf("migrated version=%d err=%v", version, err)
	}
	requireTableColumn(t, db, "action_intents", "grant_id")
	requireTableColumn(t, db, "action_intents", "provider_question_id")
	for _, table := range []string{"routines", "routine_revisions", "routine_occurrences", "routine_trigger_sources", "routine_deliveries", "routine_steps"} {
		requireTableColumn(t, db, table, "created_at")
	}
	requireTableColumn(t, db, "routine_requests", "routine_id")
	requireTableColumn(t, db, "routine_runs", "started_at")
	for _, column := range []string{"client_id", "auth_endpoint", "token_endpoint", "identity_endpoint", "scopes_json"} {
		requireTableColumn(t, db, "oauth_attempts", column)
	}
	requireTableColumn(t, db, "oauth_configs", "identity_endpoint")
	requireEpochScopedProviderQuestionIndex(t, db)
	requireTableColumn(t, db, "routine_revisions", "event_trigger_json")
	requireTableColumn(t, db, "routine_occurrences", "event_key")
	requireTableColumn(t, db, "routine_occurrences", "event_json")
	for _, column := range []string{"recovery_class", "retry_after_at", "recovery_attempts", "recovery_reason"} {
		requireTableColumn(t, db, "routine_runs", column)
	}
	for _, table := range []string{"routine_event_cursors", "routine_event_screenings"} {
		requireTableColumn(t, db, table, "created_at")
	}
	for _, column := range []string{"settlement_operation", "settlement_remote_key", "settlement_receipt_json", "settlement_receipt_ref", "settlement_error"} {
		requireTableColumn(t, db, "provider_questions", column)
	}
	requireTableColumn(t, db, "routine_steps", "settlement_question_id")
}

func insertProviderQuestionRow(t *testing.T, db *sql.DB, questionID, accountEpoch string) error {
	t.Helper()
	_, err := db.Exec(`INSERT INTO provider_questions(`+providerQuestionsColumnList+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, questionID, "cn_legacy", accountEpoch, "notion", "provider-request", 1, "notion.confirm_write", `{}`, `["allow","decline"]`, 0, 0, 0, "pending", "", "", 0, "", 0, `[]`, "", 1000, 1000)
	return err
}

func insertLegacyConnectionRow(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO connections(connection_id,provider,status,account_id,account_label,workspace_id,workspace_label,server_url,account_epoch,health_state,health_reason,checked_at,supported_actions_json,event_capabilities_json,created_at,updated_at,removed_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, "cn_legacy", "notion", "active", "acct", "Account", "ws-1", "Workspace", "http://127.0.0.1:9", "epoch-1", "ready", "", 0, `["notion.read_page"]`, `[]`, 1000, 1000, 0)
	if err != nil {
		t.Fatal(err)
	}
}

func TestConnectionMigrationFromVersionFourHasEpochScopedSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db := writeSchemaFixture(t, path, initialSchema, workSchema, selectionSchema)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	requireConnectionRepairSchema(t, s.db)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	requireReopenClean(t, path)
}

func TestConnectionMigrationFromCandidateV5RepairsSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db := writeSchemaFixture(t, path, initialSchema, workSchema, selectionSchema, candidateConnectionsSchemaV5)
	insertLegacyConnectionRow(t, db)
	if err := insertProviderQuestionRow(t, db, "pq_legacy", "epoch-1"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	requireConnectionRepairSchema(t, s.db)
	question, err := s.InspectProviderQuestion(t.Context(), "pq_legacy")
	if err != nil || question.AccountEpoch != "epoch-1" || question.ProviderRequestID != "provider-request" {
		t.Fatalf("legacy provider question did not survive migration: %+v %v", question, err)
	}
	if err = insertProviderQuestionRow(t, s.db, "pq_other_epoch", "epoch-2"); err != nil {
		t.Fatalf("same provider request in another epoch was rejected: %v", err)
	}
	if err = insertProviderQuestionRow(t, s.db, "pq_same_epoch", "epoch-2"); err == nil {
		t.Fatal("same provider request in the same epoch was not rejected")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	requireReopenClean(t, path)
}

func requireReopenClean(t *testing.T, path string) {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("reopen migrated database: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestTaskProvenanceMigrationSeparatesDeliveredAttemptsFromPreparedWorkers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	current, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = current.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`DROP TABLE work_mutation_requests`,
		`ALTER TABLE attempt_served_sources DROP COLUMN delivery_state`,
		`ALTER TABLE attempt_served_sources DROP COLUMN delivered_at`,
		`ALTER TABLE attempt_served_sources DROP COLUMN handoff_ref`,
		`ALTER TABLE work_intents DROP COLUMN delegation_id`,
		`ALTER TABLE oauth_configs DROP COLUMN issuer`,
		`ALTER TABLE oauth_configs DROP COLUMN resource`,
		`ALTER TABLE oauth_configs DROP COLUMN issuer_parameter_required`,
		`ALTER TABLE oauth_attempts DROP COLUMN issuer`,
		`ALTER TABLE oauth_attempts DROP COLUMN resource`,
		`ALTER TABLE oauth_attempts DROP COLUMN issuer_parameter_required`,
		`INSERT INTO spaces(id,name) VALUES(1,'work')`,
		`INSERT INTO attempt_served_sources(space_id,attempt_id,task_id,work_intent_id,source_type,name,scope,project_root,location,revision,content_hash,content,served_at) VALUES(1,7,0,0,'memory','thread notes','space','','',3,'hash-thread','thread content',1234)`,
		`INSERT INTO attempt_served_sources(space_id,attempt_id,task_id,work_intent_id,source_type,name,scope,project_root,location,revision,content_hash,content,served_at) VALUES(1,0,42,9,'memory','worker notes','space','','',4,'hash-worker','worker content',5678)`,
		`PRAGMA user_version=10`,
	} {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			t.Fatalf("v10 fixture statement %q: %v", statement, err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	var version int
	if err = migrated.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || int64(version) != SchemaVersion {
		t.Fatalf("migrated version=%d err=%v", version, err)
	}
	requireTableColumn(t, migrated.db, "work_mutation_requests", "response_json")
	type row struct {
		state       string
		deliveredAt int64
		handoffRef  string
	}
	values := map[int64]row{}
	rows, err := migrated.db.Query(`SELECT attempt_id,delivery_state,delivered_at,handoff_ref FROM attempt_served_sources ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var attemptID int64
		var item row
		if err = rows.Scan(&attemptID, &item.state, &item.deliveredAt, &item.handoffRef); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		values[attemptID] = item
	}
	if err = rows.Close(); err != nil {
		t.Fatal(err)
	}
	if values[7] != (row{state: "delivered", deliveredAt: 1234, handoffRef: ""}) {
		t.Fatalf("legacy Thread attempt delivery: %+v", values[7])
	}
	if values[0] != (row{state: "available", deliveredAt: 0, handoffRef: ""}) {
		t.Fatalf("legacy worker preparation was falsely marked delivered: %+v", values[0])
	}
	if err = migrated.Close(); err != nil {
		t.Fatal(err)
	}
	requireReopenClean(t, path)
}

func TestFreshDatabaseMigratesCleanlyToVersionEleven(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	requireConnectionRepairSchema(t, s.db)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	requireReopenClean(t, path)
}

func TestConnectionMigrationFromVersionSixAddsRoutineSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db := writeSchemaFixture(t, path, initialSchema, workSchema, selectionSchema, connectionsSchema)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	requireConnectionRepairSchema(t, s.db)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	requireReopenClean(t, path)
}

const candidateConnectionsSchemaV5 = `CREATE TABLE connections (
 connection_id TEXT PRIMARY KEY,
 provider TEXT NOT NULL,
 status TEXT NOT NULL,
 account_id TEXT NOT NULL,
 account_label TEXT NOT NULL,
 workspace_id TEXT NOT NULL DEFAULT '',
 workspace_label TEXT NOT NULL DEFAULT '',
 server_url TEXT NOT NULL DEFAULT '',
 account_epoch TEXT NOT NULL,
 health_state TEXT NOT NULL,
 health_reason TEXT NOT NULL DEFAULT '',
 checked_at INTEGER NOT NULL DEFAULT 0,
 supported_actions_json TEXT NOT NULL,
 event_capabilities_json TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 removed_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE connection_grants (
 grant_id TEXT PRIMARY KEY,
 connection_id TEXT NOT NULL REFERENCES connections(connection_id),
 account_epoch TEXT NOT NULL,
 action_id TEXT NOT NULL,
 target_scope_json TEXT NOT NULL,
 grant_kind TEXT NOT NULL,
 task_id INTEGER NOT NULL DEFAULT 0,
 attempt_id INTEGER NOT NULL DEFAULT 0,
 granted_by TEXT NOT NULL,
 originating_authority TEXT NOT NULL,
 expires_at INTEGER NOT NULL DEFAULT 0,
 revoked_at INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL
);
CREATE INDEX connection_grants_lookup ON connection_grants(connection_id,account_epoch,action_id,revoked_at);
CREATE TABLE action_intents (
 action_call_id TEXT PRIMARY KEY,
 idempotency_key TEXT NOT NULL,
 connection_id TEXT NOT NULL REFERENCES connections(connection_id),
 account_epoch TEXT NOT NULL,
 action_id TEXT NOT NULL,
 target_scope_json TEXT NOT NULL,
 request_digest TEXT NOT NULL,
 task_id INTEGER NOT NULL DEFAULT 0,
 attempt_id INTEGER NOT NULL DEFAULT 0,
 run_id INTEGER NOT NULL DEFAULT 0,
 step_id INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL,
 receipt_json TEXT NOT NULL DEFAULT '',
 error_text TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 confirmed_at INTEGER NOT NULL DEFAULT 0,
 UNIQUE(connection_id,account_epoch,idempotency_key)
);
CREATE TABLE provider_questions (
 question_id TEXT PRIMARY KEY,
 connection_id TEXT NOT NULL REFERENCES connections(connection_id),
 account_epoch TEXT NOT NULL,
 provider TEXT NOT NULL,
 provider_request_id TEXT NOT NULL,
 provider_request_version INTEGER NOT NULL,
 provider_action TEXT NOT NULL,
 target_json TEXT NOT NULL,
 choices_json TEXT NOT NULL,
 originating_task_id INTEGER NOT NULL DEFAULT 0,
 originating_run_id INTEGER NOT NULL DEFAULT 0,
 originating_step_id INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL,
 settled_choice TEXT NOT NULL DEFAULT '',
 settled_by TEXT NOT NULL DEFAULT '',
 settled_at INTEGER NOT NULL DEFAULT 0,
 settlement_idempotency_key TEXT NOT NULL DEFAULT '',
 expires_at INTEGER NOT NULL DEFAULT 0,
 prior_completed_step_receipts_json TEXT NOT NULL,
 continuation_ref TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 UNIQUE(connection_id,provider_request_id,provider_request_version)
);
CREATE TABLE oauth_attempts (
 attempt_id TEXT PRIMARY KEY,
 connection_id TEXT NOT NULL REFERENCES connections(connection_id),
 account_epoch TEXT NOT NULL,
 provider TEXT NOT NULL,
 mode TEXT NOT NULL,
 redirect_uri TEXT NOT NULL,
 code_challenge TEXT NOT NULL,
 state_hash TEXT NOT NULL,
 status TEXT NOT NULL,
 expires_at INTEGER NOT NULL,
 consumed_at INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL
);
CREATE TABLE oauth_configs (
 connection_id TEXT PRIMARY KEY REFERENCES connections(connection_id),
 account_epoch TEXT NOT NULL,
 provider TEXT NOT NULL,
 client_id TEXT NOT NULL,
 auth_endpoint TEXT NOT NULL,
 token_endpoint TEXT NOT NULL,
 redirect_uri TEXT NOT NULL,
 scopes_json TEXT NOT NULL,
 mode TEXT NOT NULL,
 has_client_secret INTEGER NOT NULL DEFAULT 0,
 has_relay_secret INTEGER NOT NULL DEFAULT 0,
 updated_at INTEGER NOT NULL
);
PRAGMA user_version=5;`
