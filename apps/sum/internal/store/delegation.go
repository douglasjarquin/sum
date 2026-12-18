package store

import (
	"context"
	"database/sql"
	"errors"
)

// ClaimThreadDelegation durably binds one deterministic Thread delegation key
// to a task before any selection, admission, or launch side effect. The first
// claim is accepted only while the task has no worker history; an exact replay
// may then recover that same task even though private launch argv is
// deliberately not persisted in task history.
func (s *Store) ClaimThreadDelegation(ctx context.Context, space, requestID string, taskID int64, fingerprint string) (bool, error) {
	if !validSpace(space) || requestID == "" || len(requestID) > 512 || taskID <= 0 || fingerprint == "" || len(fingerprint) > 1024 {
		return false, errors.New("invalid thread delegation claim")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return false, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "thread-delegate-task", fingerprint); err != nil {
		return false, err
	}
	var existingTask int64
	err = tx.QueryRowContext(ctx, `SELECT task_id FROM work_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existingTask)
	if err == nil {
		if existingTask != taskID {
			return false, ErrConflict
		}
		return true, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if _, err = lockTask(ctx, tx, space, taskID); err != nil {
		return false, err
	}
	var intents int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_intents WHERE task_id=?`, taskID).Scan(&intents); err != nil {
		return false, err
	}
	if intents != 0 {
		return false, errors.New("delegation refused: the task already has a worker attempt")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO work_requests(space_id,request_id,task_id) VALUES(?,?,?)`, spaceID, requestID, taskID); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return false, nil
}
