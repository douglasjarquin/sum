package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
)

func (s *Store) CancelAttempt(ctx context.Context, space, requestID string, id int64) (string, error) {
	if !validSpace(space) || requestID == "" || id <= 0 {
		return "", errors.New("invalid cancellation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var spaceID int64
	var state string
	err = tx.QueryRowContext(ctx, `SELECT spaces.id,attempts.state FROM attempts JOIN messages ON messages.id=attempts.message_id JOIN spaces ON spaces.id=messages.space_id WHERE spaces.name=? AND attempts.id=?`, space, id).Scan(&spaceID, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrStale
	}
	if err != nil {
		return "", err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "cancel-attempt", strconv.FormatInt(id, 10)); err != nil {
		return "", err
	}
	var recorded string
	err = tx.QueryRowContext(ctx, `SELECT state FROM cancellation_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&recorded)
	if err == nil {
		return recorded, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	switch state {
	case "pending":
		state = "canceled"
	case "dispatching":
		state = "cancel_requested"
	default:
		return "", ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE attempts SET state=? WHERE id=?`, state, id); err != nil {
		return "", err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO cancellation_requests(space_id,request_id,state) VALUES(?,?,?)`, spaceID, requestID, state); err != nil {
		return "", err
	}
	if err = appendUpdate(ctx, tx, spaceID, "attempt"); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return state, nil
}
