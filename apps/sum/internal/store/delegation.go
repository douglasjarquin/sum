package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// DelegationKeyPrefix namespaces the logical Thread delegation identity bound
// into launched worker intents.
const DelegationKeyPrefix = "thread-delegate-task:"

// ValidDelegationID reports whether id is empty (not delegation-bound) or a
// well-formed logical Thread delegation identity.
func ValidDelegationID(id string) bool {
	if id == "" {
		return true
	}
	if len(id) != len(DelegationKeyPrefix)+64 || !strings.HasPrefix(id, DelegationKeyPrefix) {
		return false
	}
	for _, r := range id[len(DelegationKeyPrefix):] {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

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

// CreateTaskWithThreadDelegation atomically creates a delegation task and
// durably binds its logical delegation key in one SQLite transaction. A
// conflicting bind claim therefore can never leave an orphan task behind.
// Exact replays return the originally created task; a task whose create row
// exists without its bind row is a legacy pre-fix orphan and is adopted only
// while it still has no worker history, because its create receipt already
// proves the same logical delegation.
func (s *Store) CreateTaskWithThreadDelegation(ctx context.Context, space, requestID, title, policy, bindRequestID, fingerprint string, now int64) (WorkTask, error) {
	var task WorkTask
	if !validSpace(space) || requestID == "" || title == "" || (policy != "when-ready" && policy != "on-request") || bindRequestID == "" || len(bindRequestID) > 512 || fingerprint == "" || len(fingerprint) > 1024 {
		return task, errors.New("space, request ID, title, start policy and delegation binding are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return task, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return task, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "create-task", policy+"\n"+title); err != nil {
		return task, err
	}
	if err = claimRequest(ctx, tx, spaceID, bindRequestID, "thread-delegate-task", fingerprint); err != nil {
		return task, err
	}
	var createTaskID, bindTaskID int64
	createErr := tx.QueryRowContext(ctx, `SELECT task_id FROM work_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&createTaskID)
	if createErr != nil && !errors.Is(createErr, sql.ErrNoRows) {
		return task, createErr
	}
	bindErr := tx.QueryRowContext(ctx, `SELECT task_id FROM work_requests WHERE space_id=? AND request_id=?`, spaceID, bindRequestID).Scan(&bindTaskID)
	if bindErr != nil && !errors.Is(bindErr, sql.ErrNoRows) {
		return task, bindErr
	}
	createExists := createErr == nil
	bindExists := bindErr == nil
	switch {
	case createExists && bindExists:
		if createTaskID != bindTaskID {
			return task, ErrConflict
		}
		if err = tx.Commit(); err != nil {
			return task, err
		}
		return s.InspectTask(ctx, space, createTaskID, now)
	case bindExists:
		// A bound delegation key without its create receipt is inconsistent
		// legacy state; adopting it could alias an unrelated task.
		return task, ErrConflict
	case createExists:
		if _, err = lockTask(ctx, tx, space, createTaskID); err != nil {
			return task, err
		}
		var intents int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_intents WHERE task_id=?`, createTaskID).Scan(&intents); err != nil {
			return task, err
		}
		if intents != 0 {
			return task, errors.New("delegation refused: the task already has a worker attempt")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO work_requests(space_id,request_id,task_id) VALUES(?,?,?)`, spaceID, bindRequestID, createTaskID); err != nil {
			return task, err
		}
		if err = tx.Commit(); err != nil {
			return task, err
		}
		return s.InspectTask(ctx, space, createTaskID, now)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO work_tasks(space_id,title,lifecycle,activity,start_policy) VALUES(?,?,'open','',?)`, spaceID, title, policy)
	if err != nil {
		return task, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return task, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO work_requests(space_id,request_id,task_id) VALUES(?,?,?)`, spaceID, requestID, id); err != nil {
		return task, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO work_requests(space_id,request_id,task_id) VALUES(?,?,?)`, spaceID, bindRequestID, id); err != nil {
		return task, err
	}
	if err = noteBoard(ctx, tx, id); err != nil {
		return task, err
	}
	if err = tx.Commit(); err != nil {
		return task, err
	}
	return s.InspectTask(ctx, space, id, now)
}
