package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"
)

// ServedSource is the immutable revision identity of one Memory or Skill
// source made available to a Thread or worker attempt.
type ServedSource struct {
	SourceType  string `json:"source_type"`
	Name        string `json:"name"`
	Scope       string `json:"scope"`
	ProjectRoot string `json:"project_root,omitempty"`
	Location    string `json:"location,omitempty"`
	Revision    int64  `json:"revision"`
	ContentHash string `json:"content_hash,omitempty"`
	Content     string `json:"content,omitempty"`
	ServedAt    int64  `json:"served_at"`
}

func validServedTarget(attemptID, taskID, workIntentID int64) bool {
	thread := attemptID > 0 && taskID == 0 && workIntentID == 0
	work := attemptID == 0 && taskID > 0 && workIntentID > 0
	return thread != work
}

func validateServedTarget(ctx context.Context, tx *sql.Tx, spaceID int64, attemptID, taskID, workIntentID int64) error {
	if attemptID != 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempts JOIN messages ON messages.id=attempts.message_id WHERE attempts.id=? AND messages.space_id=?`, attemptID, spaceID).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return errors.New("served-source thread attempt is not in this space")
		}
		return nil
	}
	var intentTask int64
	err := tx.QueryRowContext(ctx, `SELECT work_intents.task_id FROM work_intents JOIN work_tasks ON work_tasks.id=work_intents.task_id WHERE work_intents.id=? AND work_tasks.space_id=?`, workIntentID, spaceID).Scan(&intentTask)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("served-source worker attempt is not in this space")
	}
	if err != nil {
		return err
	}
	if intentTask != taskID {
		return errors.New("served-source worker attempt belongs to another task")
	}
	return nil
}

func insertServedSource(ctx context.Context, tx *sql.Tx, spaceID, attemptID, taskID, workIntentID int64, source ServedSource) error {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO attempt_served_sources(space_id,attempt_id,task_id,work_intent_id,source_type,name,scope,project_root,location,revision,content_hash,content,served_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, spaceID, attemptID, taskID, workIntentID, source.SourceType, source.Name, source.Scope, source.ProjectRoot, source.Location, source.Revision, source.ContentHash, source.Content, source.ServedAt); err != nil {
		return err
	}
	var revision int64
	var hash, location, content string
	err := tx.QueryRowContext(ctx, `SELECT revision,content_hash,location,content FROM attempt_served_sources WHERE attempt_id=? AND task_id=? AND work_intent_id=? AND source_type=? AND name=? AND scope=? AND project_root=?`, attemptID, taskID, workIntentID, source.SourceType, source.Name, source.Scope, source.ProjectRoot).Scan(&revision, &hash, &location, &content)
	if err != nil {
		return err
	}
	if revision != source.Revision || hash != source.ContentHash || location != source.Location || content != source.Content {
		return errors.New("conflicting served-source revision for attempt")
	}
	return nil
}

// RecordServedSources durably records the exact source revisions available to
// one Thread attempt (attemptID) or one worker attempt (taskID/workIntentID).
func (s *Store) RecordServedSources(ctx context.Context, space string, attemptID, taskID, workIntentID int64, memory []Memory, skills []SkillSource, servedAt int64) error {
	if !validSpace(space) || !validServedTarget(attemptID, taskID, workIntentID) || len(memory) > 256 || len(skills) > 256 {
		return errors.New("invalid served-source record")
	}
	if servedAt == 0 {
		servedAt = time.Now().UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return err
	}
	if err = validateServedTarget(ctx, tx, spaceID, attemptID, taskID, workIntentID); err != nil {
		return err
	}
	for _, item := range memory {
		if item.Name == "" || len(item.Name) > 128 || len(item.Content) > 64*1024 || item.Revision <= 0 || !validMemoryScope(item.Scope) {
			return errors.New("invalid served memory source")
		}
		projectRoot := item.ProjectRoot
		if item.Scope == "project" {
			if !filepath.IsAbs(projectRoot) {
				return errors.New("invalid served memory project root")
			}
			projectRoot = filepath.Clean(projectRoot)
		} else {
			projectRoot = ""
		}
		hash := item.ContentHash
		if hash == "" {
			hash = memoryContentHash(item.Content)
		}
		location := item.Location
		if location == "" && item.Scope == "project" {
			location = projectRoot
		}
		if err = insertServedSource(ctx, tx, spaceID, attemptID, taskID, workIntentID, ServedSource{SourceType: "memory", Name: item.Name, Scope: item.Scope, ProjectRoot: projectRoot, Location: location, Revision: item.Revision, ContentHash: hash, Content: item.Content, ServedAt: servedAt}); err != nil {
			return err
		}
	}
	for _, item := range skills {
		if item.Name == "" || len(item.Name) > 128 || item.Revision <= 0 || !validMemoryScope(item.Scope) || !filepath.IsAbs(item.Root) || item.RelativePath == "" {
			return errors.New("invalid served skill source")
		}
		root := filepath.Clean(item.Root)
		projectRoot := root
		if item.Scope == "space" {
			projectRoot = ""
		}
		hash := item.ContentHash
		if err = insertServedSource(ctx, tx, spaceID, attemptID, taskID, workIntentID, ServedSource{SourceType: "skill", Name: item.Name, Scope: item.Scope, ProjectRoot: projectRoot, Location: filepath.Join(root, item.RelativePath), Revision: item.Revision, ContentHash: hash, ServedAt: servedAt}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ServedSources inspects the durable source revisions for one Thread or worker attempt.
func (s *Store) ServedSources(ctx context.Context, space string, attemptID, taskID, workIntentID int64) ([]ServedSource, error) {
	result := []ServedSource{}
	if !validSpace(space) || !validServedTarget(attemptID, taskID, workIntentID) {
		return result, errors.New("invalid served-source query")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_served_sources.source_type,attempt_served_sources.name,attempt_served_sources.scope,attempt_served_sources.project_root,attempt_served_sources.location,attempt_served_sources.revision,attempt_served_sources.content_hash,attempt_served_sources.content,attempt_served_sources.served_at FROM attempt_served_sources JOIN spaces ON spaces.id=attempt_served_sources.space_id WHERE spaces.name=? AND attempt_served_sources.attempt_id=? AND attempt_served_sources.task_id=? AND attempt_served_sources.work_intent_id=? ORDER BY attempt_served_sources.source_type,attempt_served_sources.name,attempt_served_sources.scope,attempt_served_sources.project_root`, space, attemptID, taskID, workIntentID)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var source ServedSource
		if err = rows.Scan(&source.SourceType, &source.Name, &source.Scope, &source.ProjectRoot, &source.Location, &source.Revision, &source.ContentHash, &source.Content, &source.ServedAt); err != nil {
			return result, err
		}
		result = append(result, source)
	}
	return result, rows.Err()
}
