package store

import (
	"context"
	"database/sql"
	"errors"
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
