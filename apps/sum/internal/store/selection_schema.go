package store

import "database/sql"

func ensureIntentBinding(tx *sql.Tx) error {
	rows, err := tx.Query(`PRAGMA table_info(work_intents)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, kind string
		var notNull int
		var defaultValue sql.NullString
		var pk int
		if err = rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			return err
		}
		have[name] = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !have["original_core_id"] {
		if _, err = tx.Exec(`ALTER TABLE work_intents ADD COLUMN original_core_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !have["original_core_generation"] {
		if _, err = tx.Exec(`ALTER TABLE work_intents ADD COLUMN original_core_generation INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	if !have["original_account"] {
		if _, err = tx.Exec(`ALTER TABLE work_intents ADD COLUMN original_account TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !have["original_host"] {
		if _, err = tx.Exec(`ALTER TABLE work_intents ADD COLUMN original_host TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !have["reservation_id"] {
		if _, err = tx.Exec(`ALTER TABLE work_intents ADD COLUMN reservation_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if !have["limits_json"] {
		if _, err = tx.Exec(`ALTER TABLE work_intents ADD COLUMN limits_json TEXT NOT NULL DEFAULT '{}'`); err != nil {
			return err
		}
	}
	if !have["command_digest"] {
		if _, err = tx.Exec(`ALTER TABLE work_intents ADD COLUMN command_digest TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return nil
}

const selectionSchema = `CREATE TABLE work_selections (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES work_tasks(id),
  role TEXT NOT NULL,
  state TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  template TEXT NOT NULL DEFAULT '',
  requested_pin TEXT NOT NULL DEFAULT '',
  harness TEXT NOT NULL DEFAULT '',
  preference TEXT NOT NULL DEFAULT '',
  reasons_json TEXT NOT NULL,
  exclusions_json TEXT NOT NULL,
  remainder_json TEXT NOT NULL,
  spend TEXT NOT NULL DEFAULT '',
  grant_source TEXT NOT NULL DEFAULT '',
  review TEXT NOT NULL DEFAULT '',
  policy_revision TEXT NOT NULL DEFAULT '',
  template_revision TEXT NOT NULL DEFAULT '',
  policy_path TEXT NOT NULL DEFAULT '',
  pool_keys_json TEXT NOT NULL DEFAULT '[]',
  limits_json TEXT NOT NULL DEFAULT '{}',
  launch_json TEXT NOT NULL DEFAULT '{}',
  preference_applied INTEGER NOT NULL DEFAULT 0,
  admission_attempt TEXT NOT NULL DEFAULT '',
  helper_state TEXT NOT NULL,
  coordination TEXT NOT NULL DEFAULT '',
  reservation_id TEXT NOT NULL DEFAULT '',
  reservation_state TEXT NOT NULL DEFAULT '',
  reason_text TEXT NOT NULL
);
CREATE TABLE work_selection_latest (
  task_id INTEGER PRIMARY KEY REFERENCES work_tasks(id),
  selection_id INTEGER NOT NULL REFERENCES work_selections(id)
);
CREATE INDEX work_selections_task_id ON work_selections(task_id, id);
PRAGMA user_version=4;`

const selectionUpgrade = `ALTER TABLE work_selections ADD COLUMN policy_path TEXT NOT NULL DEFAULT '';
ALTER TABLE work_selections ADD COLUMN pool_keys_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE work_selections ADD COLUMN limits_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE work_selections ADD COLUMN launch_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE work_selections ADD COLUMN preference_applied INTEGER NOT NULL DEFAULT 0;
ALTER TABLE work_selections ADD COLUMN admission_attempt TEXT NOT NULL DEFAULT '';
CREATE TABLE work_selection_latest (
  task_id INTEGER PRIMARY KEY REFERENCES work_tasks(id),
  selection_id INTEGER NOT NULL REFERENCES work_selections(id)
);
INSERT INTO work_selection_latest(task_id, selection_id)
SELECT task_id, MAX(id) FROM work_selections GROUP BY task_id;
CREATE INDEX IF NOT EXISTS work_selections_task_id ON work_selections(task_id, id);
PRAGMA user_version=4;`
