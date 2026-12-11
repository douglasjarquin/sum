package store

// workSchema is applied to a version 1 Thread database.
// Display groups are derived at read time and are not columns.
const workSchema = `CREATE TABLE work_tasks (
  id INTEGER PRIMARY KEY,
  space_id INTEGER NOT NULL REFERENCES spaces(id),
  title TEXT NOT NULL,
  lifecycle TEXT NOT NULL,
  activity TEXT NOT NULL DEFAULT '',
  start_policy TEXT NOT NULL,
  backlog_since INTEGER,
  started_at INTEGER,
  closed_at INTEGER,
  closure_authority TEXT NOT NULL DEFAULT '',
  closure_evidence TEXT NOT NULL DEFAULT '',
  factory_repo TEXT NOT NULL DEFAULT '',
  factory_issue INTEGER NOT NULL DEFAULT 0,
  revision INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE work_dependencies (
  task_id INTEGER NOT NULL REFERENCES work_tasks(id),
  waits_on INTEGER NOT NULL REFERENCES work_tasks(id),
  PRIMARY KEY(task_id, waits_on)
);
CREATE TABLE work_holds (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES work_tasks(id),
  reason TEXT NOT NULL,
  released_at INTEGER
);
CREATE TABLE work_decisions (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES work_tasks(id),
  prompt TEXT NOT NULL,
  revision INTEGER NOT NULL,
  state TEXT NOT NULL,
  answer TEXT NOT NULL DEFAULT ''
);
CREATE TABLE work_intents (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES work_tasks(id),
  ordinal INTEGER NOT NULL,
  profile TEXT NOT NULL,
  harness TEXT NOT NULL,
  argv_json TEXT NOT NULL,
  parentage TEXT NOT NULL,
  parent_address TEXT NOT NULL DEFAULT '',
  cwd TEXT NOT NULL,
  state TEXT NOT NULL,
  hc_address TEXT NOT NULL DEFAULT '',
  hc_host TEXT NOT NULL DEFAULT '',
  workspace TEXT NOT NULL DEFAULT '',
  conversation TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  account TEXT NOT NULL DEFAULT '',
  outcome TEXT NOT NULL DEFAULT '',
  first_sent INTEGER NOT NULL DEFAULT 0,
  reservation_id TEXT NOT NULL DEFAULT '',
  limits_json TEXT NOT NULL DEFAULT '{}',
  command_digest TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL,
  UNIQUE(task_id, ordinal)
);
CREATE TABLE work_reports (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES work_tasks(id),
  intent_id INTEGER NOT NULL REFERENCES work_intents(id),
  request_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  content TEXT NOT NULL,
  artifact_host TEXT NOT NULL DEFAULT '',
  artifact_path TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX work_reports_request ON work_reports(task_id, request_id) WHERE request_id!='';
CREATE TABLE work_writers (
  task_id INTEGER PRIMARY KEY REFERENCES work_tasks(id),
  intent_id INTEGER NOT NULL REFERENCES work_intents(id),
  address TEXT NOT NULL,
  claimed INTEGER NOT NULL
);
CREATE TABLE work_requests (
  space_id INTEGER NOT NULL REFERENCES spaces(id),
  request_id TEXT NOT NULL,
  task_id INTEGER NOT NULL REFERENCES work_tasks(id),
  PRIMARY KEY(space_id, request_id)
);
PRAGMA user_version=2;`
