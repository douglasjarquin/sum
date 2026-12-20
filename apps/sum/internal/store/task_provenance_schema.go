package store

import "database/sql"

// taskProvenanceSchemaV11 adds transactional client mutation receipts and
// separates worker knowledge availability from actual immutable handoff
// delivery. Existing Thread attempt rows were recorded only when dispatch
// began, so they are delivered; existing worker rows were prepared before the
// launch crossed HC and are therefore honestly migrated as available rather
// than delivered.
const taskProvenanceSchemaV11 = `CREATE TABLE work_mutation_requests (
 space_id INTEGER NOT NULL REFERENCES spaces(id),
 request_id TEXT NOT NULL,
 mutation TEXT NOT NULL,
 task_id INTEGER NOT NULL REFERENCES work_tasks(id),
 fingerprint TEXT NOT NULL,
 response_json TEXT NOT NULL,
 created_at INTEGER NOT NULL,
 PRIMARY KEY(space_id,request_id)
);
CREATE INDEX work_mutation_requests_task ON work_mutation_requests(space_id,task_id,mutation);
ALTER TABLE attempt_served_sources ADD COLUMN delivery_state TEXT NOT NULL DEFAULT 'available';
ALTER TABLE attempt_served_sources ADD COLUMN delivered_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE attempt_served_sources ADD COLUMN handoff_ref TEXT NOT NULL DEFAULT '';
UPDATE attempt_served_sources SET delivery_state='delivered',delivered_at=served_at WHERE attempt_id<>0;
UPDATE attempt_served_sources SET delivery_state='available',delivered_at=0 WHERE task_id<>0;
PRAGMA user_version=11;`

func migrateTaskProvenanceV10ToV11(tx *sql.Tx) error {
	if _, err := tx.Exec(taskProvenanceSchemaV11); err != nil {
		return err
	}
	return nil
}
