package store

const routinesSchema = `ALTER TABLE action_intents ADD COLUMN provider_question_id TEXT NOT NULL DEFAULT '';
CREATE TABLE routines (
 routine_id TEXT PRIMARY KEY,
 space_id INTEGER NOT NULL REFERENCES spaces(id),
 name TEXT NOT NULL,
 state TEXT NOT NULL,
 current_revision INTEGER NOT NULL,
 next_fire_at INTEGER NOT NULL DEFAULT 0,
 last_planned_at INTEGER NOT NULL DEFAULT 0,
 paused_at INTEGER NOT NULL DEFAULT 0,
 deleted_at INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX routines_live_name ON routines(space_id,name) WHERE state!='deleted';
CREATE INDEX routines_due ON routines(state,next_fire_at);
CREATE TABLE routine_revisions (
 routine_id TEXT NOT NULL REFERENCES routines(routine_id),
 revision INTEGER NOT NULL,
 schedule_kind TEXT NOT NULL,
 schedule_spec_json TEXT NOT NULL,
 originating_authority TEXT NOT NULL,
 created_by TEXT NOT NULL,
 source_project TEXT NOT NULL DEFAULT '',
 cwd TEXT NOT NULL DEFAULT '',
 prompt TEXT NOT NULL,
 steps_json TEXT NOT NULL,
 permitted_connections_json TEXT NOT NULL,
 spend_policy_json TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 PRIMARY KEY(routine_id,revision)
);
CREATE INDEX provider_questions_routine_recovery ON provider_questions(state,expires_at);
CREATE TABLE routine_requests (
 space_id INTEGER NOT NULL REFERENCES spaces(id),
 request_id TEXT NOT NULL,
 routine_id TEXT NOT NULL REFERENCES routines(routine_id),
 revision INTEGER NOT NULL,
 PRIMARY KEY(space_id,request_id)
);
CREATE TABLE routine_occurrences (
 occurrence_id TEXT PRIMARY KEY,
 routine_id TEXT NOT NULL REFERENCES routines(routine_id),
 revision INTEGER NOT NULL,
 trigger_kind TEXT NOT NULL,
 planned_at INTEGER NOT NULL,
 missed_count INTEGER NOT NULL DEFAULT 0,
 coalesced_count INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL,
 delivery_state TEXT NOT NULL,
 delivery_at INTEGER NOT NULL DEFAULT 0,
 task_id INTEGER NOT NULL DEFAULT 0,
 run_id INTEGER NOT NULL DEFAULT 0,
 result_id INTEGER NOT NULL DEFAULT 0,
 manual_request_id TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE INDEX routine_occurrences_routine_state ON routine_occurrences(routine_id,state,planned_at);
CREATE INDEX routine_occurrences_run ON routine_occurrences(run_id);
CREATE TABLE routine_trigger_sources (
 routine_id TEXT NOT NULL REFERENCES routines(routine_id),
 trigger_kind TEXT NOT NULL,
 source_key TEXT NOT NULL,
 occurrence_id TEXT NOT NULL REFERENCES routine_occurrences(occurrence_id),
 created_at INTEGER NOT NULL,
 PRIMARY KEY(routine_id,trigger_kind,source_key)
);
CREATE INDEX routine_trigger_sources_occurrence ON routine_trigger_sources(occurrence_id);
CREATE TABLE routine_deliveries (
 delivery_id TEXT PRIMARY KEY,
 occurrence_id TEXT NOT NULL UNIQUE REFERENCES routine_occurrences(occurrence_id),
 routine_id TEXT NOT NULL REFERENCES routines(routine_id),
 space_id INTEGER NOT NULL REFERENCES spaces(id),
 state TEXT NOT NULL,
 attempts INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT '',
 delivered_at INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE INDEX routine_deliveries_state ON routine_deliveries(state,created_at);
CREATE TABLE routine_runs (
 run_id INTEGER PRIMARY KEY,
 occurrence_id TEXT NOT NULL UNIQUE REFERENCES routine_occurrences(occurrence_id),
 routine_id TEXT NOT NULL REFERENCES routines(routine_id),
 revision INTEGER NOT NULL,
 task_id INTEGER NOT NULL REFERENCES work_tasks(id),
 state TEXT NOT NULL,
 current_step_index INTEGER NOT NULL DEFAULT 0,
 pending_question_id TEXT NOT NULL DEFAULT '',
 result_id INTEGER NOT NULL DEFAULT 0,
 error_text TEXT NOT NULL DEFAULT '',
 started_at INTEGER NOT NULL,
 finished_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX routine_runs_active ON routine_runs(routine_id,state);
CREATE TABLE routine_steps (
 run_id INTEGER NOT NULL REFERENCES routine_runs(run_id),
 step_index INTEGER NOT NULL,
 step_id TEXT NOT NULL,
 kind TEXT NOT NULL,
 state TEXT NOT NULL,
 action_call_id TEXT NOT NULL DEFAULT '',
 idempotency_key TEXT NOT NULL DEFAULT '',
 output_json TEXT NOT NULL DEFAULT '{}',
 receipt_json TEXT NOT NULL DEFAULT '{}',
 error_text TEXT NOT NULL DEFAULT '',
 dispatched_at INTEGER NOT NULL DEFAULT 0,
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 PRIMARY KEY(run_id,step_index)
);
PRAGMA user_version=7;`
