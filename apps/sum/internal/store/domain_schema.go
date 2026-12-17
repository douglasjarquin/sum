package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// domainSchemaV9 carries forward all preexisting rows while making scoped
// source provenance, rich results, declarative views, and served-source
// snapshots explicit. Memory is rebuilt because its identity now includes
// scope and project root; the other v8 tables gain additive columns.
const domainSchemaV9 = `CREATE TABLE memory_v9 (
 space_id INTEGER NOT NULL REFERENCES spaces(id),
 name TEXT NOT NULL,
 scope TEXT NOT NULL DEFAULT 'space',
 project_root TEXT NOT NULL DEFAULT '',
 location TEXT NOT NULL DEFAULT '',
 content TEXT NOT NULL,
 revision INTEGER NOT NULL,
 content_hash TEXT NOT NULL DEFAULT '',
 updated_by TEXT NOT NULL DEFAULT '',
 origin TEXT NOT NULL DEFAULT '',
 updated_at INTEGER NOT NULL DEFAULT 0,
 last_request_id TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(space_id,name,scope,project_root)
);
INSERT INTO memory_v9(space_id,name,scope,project_root,location,content,revision,content_hash,updated_by,origin,updated_at,last_request_id)
SELECT space_id,name,'space','','',content,revision,'','legacy','legacy',0,'' FROM memory;
DROP TABLE memory;
ALTER TABLE memory_v9 RENAME TO memory;
ALTER TABLE skill_sources ADD COLUMN scope TEXT NOT NULL DEFAULT 'project';
ALTER TABLE skill_sources ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_sources ADD COLUMN content_hash_status TEXT NOT NULL DEFAULT 'computed';
ALTER TABLE skill_sources ADD COLUMN updated_by TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_sources ADD COLUMN origin TEXT NOT NULL DEFAULT 'legacy';
ALTER TABLE skill_sources ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE skill_sources ADD COLUMN last_request_id TEXT NOT NULL DEFAULT '';
ALTER TABLE skill_requests ADD COLUMN response_json TEXT NOT NULL DEFAULT '';
ALTER TABLE results ADD COLUMN evidence_class TEXT NOT NULL DEFAULT 'worker_report';
ALTER TABLE results ADD COLUMN task_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE results ADD COLUMN attempt_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE results ADD COLUMN work_intent_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE results ADD COLUMN checks_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE results ADD COLUMN source_refs_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE results ADD COLUMN produced_by TEXT NOT NULL DEFAULT '';
ALTER TABLE results ADD COLUMN produced_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE results ADD COLUMN candidate_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE views ADD COLUMN title TEXT NOT NULL DEFAULT '';
ALTER TABLE views ADD COLUMN description TEXT NOT NULL DEFAULT '';
ALTER TABLE views ADD COLUMN spec_json TEXT NOT NULL DEFAULT '';
ALTER TABLE views ADD COLUMN created_by TEXT NOT NULL DEFAULT '';
ALTER TABLE views ADD COLUMN updated_by TEXT NOT NULL DEFAULT '';
ALTER TABLE views ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE view_requests ADD COLUMN response_json TEXT NOT NULL DEFAULT '';
CREATE TABLE memory_edit_requests (
 space_id INTEGER NOT NULL REFERENCES spaces(id),
 request_id TEXT NOT NULL,
 response_json TEXT NOT NULL,
 PRIMARY KEY(space_id,request_id)
);
CREATE TABLE skill_edit_requests (
 space_id INTEGER NOT NULL REFERENCES spaces(id),
 request_id TEXT NOT NULL,
 response_json TEXT NOT NULL,
 PRIMARY KEY(space_id,request_id)
);
CREATE TABLE attempt_served_sources (
 id INTEGER PRIMARY KEY,
 space_id INTEGER NOT NULL REFERENCES spaces(id),
 attempt_id INTEGER NOT NULL DEFAULT 0,
 task_id INTEGER NOT NULL DEFAULT 0,
 work_intent_id INTEGER NOT NULL DEFAULT 0,
 source_type TEXT NOT NULL,
 name TEXT NOT NULL,
 scope TEXT NOT NULL,
 project_root TEXT NOT NULL DEFAULT '',
 location TEXT NOT NULL DEFAULT '',
 revision INTEGER NOT NULL,
 content_hash TEXT NOT NULL DEFAULT '',
 content TEXT NOT NULL DEFAULT '',
 served_at INTEGER NOT NULL,
 UNIQUE(attempt_id,task_id,work_intent_id,source_type,name,scope,project_root)
);
CREATE INDEX attempt_served_sources_space ON attempt_served_sources(space_id,id);
CREATE INDEX attempt_served_sources_attempt ON attempt_served_sources(attempt_id);
CREATE INDEX attempt_served_sources_task ON attempt_served_sources(task_id,work_intent_id);
PRAGMA user_version=9;`

func migrateDomainV8ToV9(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, domainSchemaV9); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT space_id,name,kind_filter FROM views WHERE spec_json=''`)
	if err != nil {
		return err
	}
	type legacyView struct {
		spaceID    int64
		name, kind string
	}
	legacy := []legacyView{}
	for rows.Next() {
		var item legacyView
		if err = rows.Scan(&item.spaceID, &item.name, &item.kind); err != nil {
			rows.Close()
			return err
		}
		legacy = append(legacy, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	for _, item := range legacy {
		spec := legacyResultViewSpec(item.name, item.kind)
		encoded, err := json.Marshal(spec)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE views SET spec_json=?,created_by=?,updated_by=? WHERE space_id=? AND name=? AND spec_json=''`, string(encoded), "legacy", "legacy", item.spaceID, item.name); err != nil {
			return err
		}
	}
	memoryRows, err := tx.QueryContext(ctx, `SELECT space_id,name,scope,project_root,content FROM memory WHERE content_hash=''`)
	if err != nil {
		return err
	}
	type memoryRow struct {
		spaceID                    int64
		name, scope, root, content string
	}
	memories := []memoryRow{}
	for memoryRows.Next() {
		var item memoryRow
		if err = memoryRows.Scan(&item.spaceID, &item.name, &item.scope, &item.root, &item.content); err != nil {
			memoryRows.Close()
			return err
		}
		memories = append(memories, item)
	}
	if err = memoryRows.Err(); err != nil {
		memoryRows.Close()
		return err
	}
	if err = memoryRows.Close(); err != nil {
		return err
	}
	for _, item := range memories {
		if _, err = tx.ExecContext(ctx, `UPDATE memory SET content_hash=? WHERE space_id=? AND name=? AND scope=? AND project_root=?`, memoryContentHash(item.content), item.spaceID, item.name, item.scope, item.root); err != nil {
			return err
		}
	}
	skillRows, err := tx.QueryContext(ctx, `SELECT space_id,name,root,relative_path FROM skill_sources WHERE content_hash=''`)
	if err != nil {
		return err
	}
	type skillRow struct {
		spaceID              int64
		name, root, relative string
	}
	skills := []skillRow{}
	for skillRows.Next() {
		var item skillRow
		if err = skillRows.Scan(&item.spaceID, &item.name, &item.root, &item.relative); err != nil {
			skillRows.Close()
			return err
		}
		skills = append(skills, item)
	}
	if err = skillRows.Err(); err != nil {
		skillRows.Close()
		return err
	}
	if err = skillRows.Close(); err != nil {
		return err
	}
	for _, item := range skills {
		hash, hashErr := hashSkillFile(item.root, item.relative)
		if hashErr != nil {
			if _, err = tx.ExecContext(ctx, `UPDATE skill_sources SET content_hash_status='unreadable_at_migration' WHERE space_id=? AND name=?`, item.spaceID, item.name); err != nil {
				return err
			}
			continue
		}
		if _, err = tx.ExecContext(ctx, `UPDATE skill_sources SET content_hash=?,content_hash_status='computed' WHERE space_id=? AND name=?`, hash, item.spaceID, item.name); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE skill_sources SET updated_by='legacy' WHERE updated_by=''`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE results SET produced_by=origin WHERE produced_by=''`); err != nil {
		return err
	}
	return backfillLegacyRequestResponses(ctx, tx)
}

func backfillLegacyRequestResponses(ctx context.Context, tx *sql.Tx) error {
	viewRows, err := tx.QueryContext(ctx, `SELECT space_id,request_id,name,kind_filter,revision FROM view_requests WHERE response_json=''`)
	if err != nil {
		return err
	}
	type viewRequest struct {
		spaceID, revision     int64
		requestID, name, kind string
	}
	viewRequests := []viewRequest{}
	for viewRows.Next() {
		var item viewRequest
		if err = viewRows.Scan(&item.spaceID, &item.requestID, &item.name, &item.kind, &item.revision); err != nil {
			viewRows.Close()
			return err
		}
		viewRequests = append(viewRequests, item)
	}
	if err = viewRows.Err(); err != nil {
		viewRows.Close()
		return err
	}
	if err = viewRows.Close(); err != nil {
		return err
	}
	for _, item := range viewRequests {
		view, scanErr := scanView(tx.QueryRowContext(ctx, `SELECT `+viewColumns+` FROM views WHERE space_id=? AND name=?`, item.spaceID, item.name))
		if scanErr != nil || view.Revision != item.revision {
			view = View{Name: item.name, KindFilter: item.kind, Revision: item.revision, Spec: legacyResultViewSpec(item.name, item.kind), CreatedBy: "legacy", UpdatedBy: "legacy"}
		}
		encoded, marshalErr := json.Marshal(view)
		if marshalErr != nil {
			return marshalErr
		}
		if _, err = tx.ExecContext(ctx, `UPDATE view_requests SET response_json=? WHERE space_id=? AND request_id=?`, string(encoded), item.spaceID, item.requestID); err != nil {
			return err
		}
	}
	skillRows, err := tx.QueryContext(ctx, `SELECT space_id,request_id,name,root,relative_path,revision FROM skill_requests WHERE response_json=''`)
	if err != nil {
		return err
	}
	type skillRequest struct {
		spaceID, revision               int64
		requestID, name, root, relative string
	}
	skillRequests := []skillRequest{}
	for skillRows.Next() {
		var item skillRequest
		if err = skillRows.Scan(&item.spaceID, &item.requestID, &item.name, &item.root, &item.relative, &item.revision); err != nil {
			skillRows.Close()
			return err
		}
		skillRequests = append(skillRequests, item)
	}
	if err = skillRows.Err(); err != nil {
		skillRows.Close()
		return err
	}
	if err = skillRows.Close(); err != nil {
		return err
	}
	for _, item := range skillRequests {
		source, scanErr := scanSkillSource(tx.QueryRowContext(ctx, `SELECT `+skillSourceColumns+` FROM skill_sources WHERE space_id=? AND name=?`, item.spaceID, item.name))
		if scanErr != nil || source.Revision != item.revision {
			source = SkillSource{Name: item.name, Root: item.root, RelativePath: item.relative, Revision: item.revision, Scope: "project", UpdatedBy: "legacy", Origin: "legacy"}
		}
		encoded, marshalErr := json.Marshal(source)
		if marshalErr != nil {
			return marshalErr
		}
		if _, err = tx.ExecContext(ctx, `UPDATE skill_requests SET response_json=? WHERE space_id=? AND request_id=?`, string(encoded), item.spaceID, item.requestID); err != nil {
			return err
		}
	}
	return nil
}
