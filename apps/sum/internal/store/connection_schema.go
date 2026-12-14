package store

const connectionsSchema = `CREATE TABLE connections (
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
