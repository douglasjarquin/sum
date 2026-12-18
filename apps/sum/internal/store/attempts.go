package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"
)

type Attempt struct {
	ID              int64  `json:"id"`
	MessageID       int64  `json:"message_id"`
	ParentAttemptID int64  `json:"parent_attempt_id,omitempty"`
	State           string `json:"state"`
	BackendRef      string `json:"backend_ref,omitempty"`
	Outcome         string `json:"outcome,omitempty"`
	Text            string `json:"text,omitempty"`
}

func (s *Store) InspectAttempt(ctx context.Context, id int64) (Attempt, error) {
	var attempt Attempt
	if id <= 0 {
		return attempt, errors.New("attempt ID is required")
	}
	err := s.db.QueryRowContext(ctx, `SELECT attempts.id,attempts.message_id,COALESCE(continuations.parent_attempt_id,0),attempts.state,attempts.backend_ref,attempts.outcome,COALESCE((SELECT group_concat(text,'') FROM (SELECT text FROM assistant_chunks WHERE attempt_id=attempts.id ORDER BY ordinal)),'') FROM attempts LEFT JOIN continuations ON continuations.child_attempt_id=attempts.id WHERE attempts.id=?`, id).Scan(&attempt.ID, &attempt.MessageID, &attempt.ParentAttemptID, &attempt.State, &attempt.BackendRef, &attempt.Outcome, &attempt.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return attempt, errors.New("attempt not found")
	}
	return attempt, err
}

func (s *Store) BeginDispatch(ctx context.Context, id int64, backendRef string) error {
	if backendRef == "" {
		return errors.New("backend attempt reference is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var spaceID int64
	var state string
	err = tx.QueryRowContext(ctx, `SELECT messages.space_id,attempts.state FROM attempts JOIN messages ON messages.id=attempts.message_id WHERE attempts.id=?`, id).Scan(&spaceID, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	if state != "pending" {
		return ErrStale
	}
	servedAt := time.Now().UnixMilli()
	memoryRows, err := tx.QueryContext(ctx, `SELECT `+memoryColumns+` FROM memory WHERE space_id=? AND (memory.scope='space' OR EXISTS (SELECT 1 FROM projects WHERE projects.space_id=memory.space_id AND projects.root=memory.project_root))`, spaceID)
	if err != nil {
		return err
	}
	for memoryRows.Next() {
		item, scanErr := scanMemory(memoryRows)
		if scanErr != nil {
			memoryRows.Close()
			return scanErr
		}
		if err = insertServedSource(ctx, tx, spaceID, id, 0, 0, ServedSource{SourceType: "memory", Name: item.Name, Scope: item.Scope, ProjectRoot: item.ProjectRoot, Location: item.Location, Revision: item.Revision, ContentHash: item.ContentHash, Content: item.Content, ServedAt: servedAt, DeliveryState: ServedSourceDelivered, DeliveredAt: servedAt}); err != nil {
			memoryRows.Close()
			return err
		}
	}
	if err = memoryRows.Err(); err != nil {
		memoryRows.Close()
		return err
	}
	if err = memoryRows.Close(); err != nil {
		return err
	}
	skillRows, err := tx.QueryContext(ctx, `SELECT `+skillSourceColumns+` FROM skill_sources WHERE space_id=? AND EXISTS (SELECT 1 FROM projects WHERE projects.space_id=skill_sources.space_id AND projects.root=skill_sources.root)`, spaceID)
	if err != nil {
		return err
	}
	for skillRows.Next() {
		item, scanErr := scanSkillSource(skillRows)
		if scanErr != nil {
			skillRows.Close()
			return scanErr
		}
		contentHash, content, readErr := readSkillFileSnapshot(item.Root, item.RelativePath)
		if readErr != nil {
			continue
		}
		projectRoot := item.Root
		if item.Scope == "space" {
			projectRoot = ""
		}
		if err = insertServedSource(ctx, tx, spaceID, id, 0, 0, ServedSource{SourceType: "skill", Name: item.Name, Scope: item.Scope, ProjectRoot: projectRoot, Location: filepath.Join(item.Root, item.RelativePath), Revision: item.Revision, ContentHash: contentHash, Content: content, ServedAt: servedAt, DeliveryState: ServedSourceDelivered, DeliveredAt: servedAt}); err != nil {
			skillRows.Close()
			return err
		}
	}
	if err = skillRows.Err(); err != nil {
		skillRows.Close()
		return err
	}
	if err = skillRows.Close(); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE attempts SET state='dispatching',backend_ref=? WHERE id=?`, backendRef, id); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "attempt"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) FinishAttempt(ctx context.Context, id int64, backendRef, outcome string) error {
	if backendRef == "" || outcome == "" {
		return errors.New("backend evidence and outcome are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var spaceID int64
	var state, storedRef string
	err = tx.QueryRowContext(ctx, `SELECT messages.space_id,attempts.state,attempts.backend_ref FROM attempts JOIN messages ON messages.id=attempts.message_id WHERE attempts.id=?`, id).Scan(&spaceID, &state, &storedRef)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	if (state != "dispatching" && state != "cancel_requested" && state != "uncertain") || storedRef != backendRef {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE attempts SET state='completed',outcome=? WHERE id=?`, outcome, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `WITH RECURSIVE descendants(id) AS (SELECT child_attempt_id FROM continuations WHERE parent_attempt_id=? UNION ALL SELECT continuations.child_attempt_id FROM continuations JOIN descendants ON continuations.parent_attempt_id=descendants.id) UPDATE attempts SET state='canceled',outcome='superseded by matching outcome' WHERE state='pending' AND id IN (SELECT id FROM descendants)`, id); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "attempt"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MarkInterrupted(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT attempts.id,messages.space_id FROM attempts JOIN messages ON messages.id=attempts.message_id WHERE attempts.state IN ('dispatching','cancel_requested') ORDER BY attempts.id`)
	if err != nil {
		return err
	}
	type item struct{ id, spaceID int64 }
	var pending []item
	for rows.Next() {
		var a item
		if err = rows.Scan(&a.id, &a.spaceID); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, a)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	for _, a := range pending {
		if _, err = tx.ExecContext(ctx, `UPDATE attempts SET state='uncertain' WHERE id=?`, a.id); err != nil {
			return err
		}
		if err = appendUpdate(ctx, tx, a.spaceID, "attempt"); err != nil {
			return err
		}
	}
	return tx.Commit()
}
