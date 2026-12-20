package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

var ErrStaleTaskRevision = errors.New("stale task revision")

// TaskRevisionConflictError is the typed optimistic-concurrency conflict for
// a client mutation whose displayed task projection is no longer current. It
// also matches ErrStale so existing conflict handling treats it as a revision
// conflict rather than a transport failure.
type TaskRevisionConflictError struct {
	TaskID   int64
	Expected int64
	Current  int64
}

func (e *TaskRevisionConflictError) Error() string {
	return fmt.Sprintf("stale task revision: expected %d but task %d is at revision %d", e.Expected, e.TaskID, e.Current)
}

func (e *TaskRevisionConflictError) Is(target error) bool {
	return target == ErrStaleTaskRevision || target == ErrStale
}

// TaskMutationGuard is the client authority attached to an operator task
// lifecycle mutation. RequestID is the durable command id; ExpectedRevision is
// the exact displayed task revision the operator acted on.
type TaskMutationGuard struct {
	RequestID        string `json:"request_id"`
	ExpectedRevision int64  `json:"expected_revision"`
}

type taskMutationFingerprint struct {
	Mutation         string `json:"mutation"`
	TaskID           int64  `json:"task_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	Payload          string `json:"payload"`
}

func encodeTaskMutationFingerprint(mutation string, taskID int64, guard TaskMutationGuard, payload string) (string, error) {
	encoded, err := json.Marshal(taskMutationFingerprint{Mutation: mutation, TaskID: taskID, ExpectedRevision: guard.ExpectedRevision, Payload: payload})
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func validateTaskMutationGuard(guard TaskMutationGuard) error {
	if guard.RequestID == "" || len(guard.RequestID) > 512 {
		return errors.New("task mutation requires a bounded command request id")
	}
	if guard.ExpectedRevision <= 0 {
		return errors.New("task mutation requires the displayed positive expected revision")
	}
	return nil
}

// mutateGuarded applies one operator task mutation in the same SQLite
// transaction that deduplicates its command id and checks its optimistic task
// revision. A replay of the exact command returns the recorded post-mutation
// projection without reapplying the transition, even when newer mutations have
// since moved the task forward. Reusing the command id for any other payload
// or target conflicts fail-closed.
func (s *Store) mutateGuarded(ctx context.Context, space string, id, now int64, mutation, payload string, guard TaskMutationGuard, fn func(*sql.Tx, *rowTask) error) (WorkTask, error) {
	if err := validateTaskMutationGuard(guard); err != nil {
		return WorkTask{}, err
	}
	fingerprint, err := encodeTaskMutationFingerprint(mutation, id, guard, payload)
	if err != nil {
		return WorkTask{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkTask{}, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return WorkTask{}, err
	}
	var existingMutation, existingFingerprint, responseJSON string
	var existingTaskID int64
	err = tx.QueryRowContext(ctx, `SELECT mutation,task_id,fingerprint,response_json FROM work_mutation_requests WHERE space_id=? AND request_id=?`, spaceID, guard.RequestID).Scan(&existingMutation, &existingTaskID, &existingFingerprint, &responseJSON)
	if err == nil {
		if existingMutation != mutation || existingTaskID != id || existingFingerprint != fingerprint {
			return WorkTask{}, ErrConflict
		}
		var outcome WorkTask
		if unmarshalErr := json.Unmarshal([]byte(responseJSON), &outcome); unmarshalErr != nil || outcome.ID != id {
			return WorkTask{}, errors.New("recorded task mutation outcome is not usable")
		}
		return outcome, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return WorkTask{}, err
	}
	task, err := lockTask(ctx, tx, space, id)
	if err != nil {
		return WorkTask{}, err
	}
	if task.Revision != guard.ExpectedRevision {
		return WorkTask{}, &TaskRevisionConflictError{TaskID: id, Expected: guard.ExpectedRevision, Current: task.Revision}
	}
	if err = fn(tx, &task); err != nil {
		return WorkTask{}, err
	}
	if err = noteBoard(ctx, tx, id); err != nil {
		return WorkTask{}, err
	}
	outcome, err := readTask(ctx, tx, space, id, now)
	if err != nil {
		return WorkTask{}, err
	}
	encoded, err := json.Marshal(outcome)
	if err != nil {
		return WorkTask{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO work_mutation_requests(space_id,request_id,mutation,task_id,fingerprint,response_json,created_at) VALUES(?,?,?,?,?,?,?)`, spaceID, guard.RequestID, mutation, id, fingerprint, string(encoded), now); err != nil {
		return WorkTask{}, err
	}
	if err = tx.Commit(); err != nil {
		return WorkTask{}, err
	}
	return outcome, nil
}

func (s *Store) QueueTaskGuarded(ctx context.Context, space string, id, now int64, guard TaskMutationGuard) (WorkTask, error) {
	return s.mutateGuarded(ctx, space, id, now, "queue-task", "", guard, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "open" || task.StartedAt != 0 {
			return ErrNotStartable
		}
		if task.StartPolicy == "when-ready" {
			return ErrAlreadyQueued
		}
		task.StartPolicy = "when-ready"
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET start_policy='when-ready', revision=revision+1 WHERE id=?`, id)
		return err
	})
}

func (s *Store) StartTaskGuarded(ctx context.Context, space string, id, now int64, guard TaskMutationGuard) (WorkTask, error) {
	return s.mutateGuarded(ctx, space, id, now, "start-task", "", guard, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle == "done" || task.Lifecycle == "dropped" {
			return ErrNotStartable
		}
		blocked, held, err := blocks(ctx, tx, id)
		if err != nil {
			return err
		}
		if blocked {
			return ErrBlocked
		}
		if held {
			return ErrHeld
		}
		if task.Lifecycle == "active" && task.BacklogSince == 0 {
			return ErrNotStartable
		}
		if task.Lifecycle == "open" {
			_, err = tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='active', activity='starting', started_at=?, revision=revision+1 WHERE id=?`, now, id)
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE work_tasks SET backlog_since=NULL, activity='starting', revision=revision+1 WHERE id=?`, id)
		return err
	})
}

func (s *Store) ParkTaskGuarded(ctx context.Context, space string, id, now int64, guard TaskMutationGuard) (WorkTask, error) {
	return s.mutateGuarded(ctx, space, id, now, "park-task", "", guard, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "active" || task.BacklogSince != 0 {
			return ErrNotParkable
		}
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET backlog_since=?, activity='idle', revision=revision+1 WHERE id=?`, now, id)
		return err
	})
}

func (s *Store) ResumeTaskGuarded(ctx context.Context, space string, id, now int64, guard TaskMutationGuard) (WorkTask, error) {
	return s.mutateGuarded(ctx, space, id, now, "resume-task", "", guard, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "active" || task.BacklogSince == 0 {
			return ErrNotParked
		}
		blocked, held, err := blocks(ctx, tx, id)
		if err != nil {
			return err
		}
		if blocked {
			return ErrBlocked
		}
		if held {
			return ErrHeld
		}
		activity := "starting"
		var claimed int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1`, id).Scan(&claimed)
		if err != nil {
			return err
		}
		if claimed == 1 {
			activity = "running"
		}
		_, err = tx.ExecContext(ctx, `UPDATE work_tasks SET backlog_since=NULL, activity=?, revision=revision+1 WHERE id=?`, activity, id)
		return err
	})
}

func (s *Store) CloseTaskGuarded(ctx context.Context, space string, id, now int64, evidence, authority string, guard TaskMutationGuard) (WorkTask, error) {
	if evidence == "" || authority == "" {
		return WorkTask{}, ErrCloseEvidence
	}
	payloadParts, err := json.Marshal([]string{evidence, authority})
	if err != nil {
		return WorkTask{}, err
	}
	return s.mutateGuarded(ctx, space, id, now, "close-task", string(payloadParts), guard, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle == "done" {
			if task.ClosureEvidence == evidence && task.ClosureAuthority == authority {
				return nil
			}
			return ErrConflict
		}
		if task.Lifecycle != "active" && task.Lifecycle != "open" {
			return ErrNotStartable
		}
		if err := refuseOpenReservation(ctx, tx, id); err != nil {
			return err
		}
		var claimed int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1`, id).Scan(&claimed); err != nil {
			return err
		}
		if claimed != 0 {
			return ErrWriterClaimed
		}
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='done', activity='', closed_at=?, closure_evidence=?, closure_authority=?, backlog_since=NULL, revision=revision+1 WHERE id=?`, now, evidence, authority, id)
		return err
	})
}

func (s *Store) DropTaskGuarded(ctx context.Context, space string, id, now int64, guard TaskMutationGuard) (WorkTask, error) {
	return s.mutateGuarded(ctx, space, id, now, "cancel-task", "", guard, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "open" && task.Lifecycle != "active" {
			return ErrNotStartable
		}
		if err := refuseOpenReservation(ctx, tx, id); err != nil {
			return err
		}
		var claimed int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1`, id).Scan(&claimed); err != nil {
			return err
		}
		if claimed != 0 {
			return ErrWriterClaimed
		}
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='dropped', activity='', closed_at=?, backlog_since=NULL, revision=revision+1 WHERE id=?`, now, id)
		return err
	})
}
