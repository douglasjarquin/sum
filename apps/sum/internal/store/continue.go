package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

func (s *Store) ContinueAttempt(ctx context.Context, space, requestID string, parentID int64) (int64, error) {
	if !validSpace(space) || requestID == "" || parentID <= 0 {
		return 0, errors.New("invalid continuation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var spaceID, messageID int64
	var state string
	err = tx.QueryRowContext(ctx, `SELECT spaces.id,messages.id,attempts.state FROM attempts JOIN messages ON messages.id=attempts.message_id JOIN spaces ON spaces.id=messages.space_id WHERE spaces.name=? AND attempts.id=?`, space, parentID).Scan(&spaceID, &messageID, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrStale
	}
	if err != nil {
		return 0, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "continue-attempt", strconv.FormatInt(parentID, 10)); err != nil {
		return 0, err
	}
	var existing int64
	err = tx.QueryRowContext(ctx, `SELECT child_attempt_id FROM continuation_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existing)
	if err == nil {
		return existing, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if state != "uncertain" {
		return 0, ErrStale
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM continuations JOIN attempts ON attempts.id=continuations.child_attempt_id WHERE continuations.parent_attempt_id=? AND attempts.state!='canceled'`, parentID).Scan(&count); err != nil {
		return 0, err
	}
	if count != 0 {
		return 0, ErrStale
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO attempts(message_id,state) VALUES(?,'pending')`, messageID)
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO continuations(parent_attempt_id,child_attempt_id) VALUES(?,?)`, parentID, id); err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO continuation_requests(space_id,request_id,child_attempt_id) VALUES(?,?,?)`, spaceID, requestID, id); err != nil {
		return 0, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "attempt"); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}
