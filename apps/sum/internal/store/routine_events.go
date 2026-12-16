package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
)

// Event poll snapshot identity: a poll result may commit only when every
// element captured before the network fetch is unchanged inside the commit
// transaction. Any rule revision, rule pause/resume, connection transition,
// account replacement, or cursor reset discards the late poll result.
type EventPollSnapshot struct {
	RoutineID        string
	Revision         int64
	RoutineState     string
	ConnectionID     string
	ConnectionStatus string
	AccountEpoch     string
	CursorGeneration int64
}

type PolledEvent struct {
	EventKey    string
	RunID       int64
	RunAttempt  int64
	Workflow    string
	Branch      string
	URL         string
	Conclusion  string
	Summary     string
	EventJSON   string
	ObservedAt  int64
	Disposition string
	Reason      string
}

type EventPollCommit struct {
	RoutineID      string
	Snapshot       EventPollSnapshot
	Now            int64
	PollSeconds    int64
	Baseline       bool
	BaselineCursor string
	ScanFloor      int64
	Events         []PolledEvent
	NewCursor      string
	ContinuityGap  bool
	GapReason      string
	Resync         bool
	RetainedWindow int64
}

type EventPollCommitResult struct {
	Committed     bool
	DiscardReason string
	Occurrences   []string
}

type DueEventRoutine struct {
	Routine   Routine
	Revision  RoutineRevision
	Cursor    RoutineEventCursor
	HasCursor bool
}

func validateEventTriggerTx(ctx context.Context, tx *sql.Tx, revision RoutineRevision, now int64) error {
	if revision.ScheduleKind != RoutineScheduleEvent {
		if revision.EventTrigger != nil {
			return errors.New("an event trigger is only valid on an event routine")
		}
		return nil
	}
	trigger := revision.EventTrigger
	if trigger == nil {
		return errors.New("event routines require a typed event trigger")
	}
	connection, err := scanConnection(tx.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE connection_id=?`, trigger.ConnectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: event connection %s is missing", ErrRoutineBindingInvalid, trigger.ConnectionID)
	}
	if err != nil {
		return err
	}
	if connection.AccountEpoch != trigger.AccountEpoch {
		return fmt.Errorf("%w: event connection %s account epoch changed", ErrRoutineBindingInvalid, trigger.ConnectionID)
	}
	if connection.Status != ConnectionActive {
		return fmt.Errorf("%w: event connection %s is %s", ErrRoutineBindingInvalid, trigger.ConnectionID, connection.Status)
	}
	if !slices.Contains(connection.EventCapabilities, RoutineEventSourceGitHubCIFailure) {
		return fmt.Errorf("%w: connection %s does not declare the qualified %s event capability", ErrRoutineBindingInvalid, trigger.ConnectionID, RoutineEventSourceGitHubCIFailure)
	}
	grant, err := scanGrant(tx.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM connection_grants WHERE grant_id=?`, trigger.GrantID))
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: event grant %s is missing", ErrRoutineBindingInvalid, trigger.GrantID)
	}
	if err != nil {
		return err
	}
	if grant.ConnectionID != trigger.ConnectionID || grant.AccountEpoch != trigger.AccountEpoch {
		return fmt.Errorf("%w: event grant %s identity does not match the trigger binding", ErrRoutineBindingInvalid, trigger.GrantID)
	}
	if grant.ActionID != "github.ci.list_runs" {
		return fmt.Errorf("%w: event grant %s must authorize github.ci.list_runs polling", ErrRoutineBindingInvalid, trigger.GrantID)
	}
	if grant.GrantKind != "standing" {
		return fmt.Errorf("%w: event grant %s is not a standing routine grant", ErrRoutineBindingInvalid, trigger.GrantID)
	}
	if grant.RevokedAt != 0 || (grant.ExpiresAt != 0 && grant.ExpiresAt <= now) {
		return fmt.Errorf("%w: event grant %s is revoked or expired", ErrRoutineBindingInvalid, trigger.GrantID)
	}
	if !TargetScopeCovers(connection.Provider, grant.TargetScope, TargetScope{Owner: trigger.Owner, Repo: trigger.Repo}) {
		return fmt.Errorf("%w: event grant %s does not cover the exact trigger repository", ErrRoutineBindingInvalid, trigger.GrantID)
	}
	return nil
}

func scanEventCursorRow(ctx context.Context, tx *sql.Tx, routineID string) (RoutineEventCursor, error) {
	cursor, err := scanRoutineEventCursor(tx.QueryRowContext(ctx, `SELECT `+routineEventCursorColumns+` FROM routine_event_cursors WHERE routine_id=?`, routineID))
	if errors.Is(err, sql.ErrNoRows) {
		return cursor, errors.New("event cursor not found")
	}
	return cursor, err
}

func (s *Store) InspectEventCursor(ctx context.Context, routineID string) (RoutineEventCursor, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RoutineEventCursor{}, err
	}
	defer tx.Rollback()
	cursor, err := scanEventCursorRow(ctx, tx, routineID)
	if err != nil {
		return cursor, err
	}
	return cursor, tx.Commit()
}

func (s *Store) ListEventScreenings(ctx context.Context, routineID string, limit int64) ([]RoutineEventScreening, error) {
	screenings := make([]RoutineEventScreening, 0)
	if routineID == "" || limit <= 0 || limit > 500 {
		return screenings, errors.New("event screening history requires a routine and bounded limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routineEventScreeningColumns+` FROM routine_event_screenings WHERE routine_id=? ORDER BY created_at DESC,event_key DESC LIMIT ?`, routineID, limit)
	if err != nil {
		return screenings, err
	}
	defer rows.Close()
	for rows.Next() {
		screening, scanErr := scanRoutineEventScreening(rows)
		if scanErr != nil {
			return screenings, scanErr
		}
		screenings = append(screenings, screening)
	}
	return screenings, rows.Err()
}

// ListDueEventRoutines returns enabled event routines whose next poll time has
// arrived, along with their current revisions and cursor state when present.
func (s *Store) ListDueEventRoutines(ctx context.Context, now int64, limit int64) ([]DueEventRoutine, error) {
	due := make([]DueEventRoutine, 0)
	if now <= 0 || limit <= 0 {
		return due, errors.New("due event routine scan requires a positive time and limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routineColumns+`,`+routineRevisionColumnsPrefixed+`,`+routineEventCursorColumnsPrefixed+` FROM `+routineFrom+` JOIN routine_revisions ON routine_revisions.routine_id=routines.routine_id AND routine_revisions.revision=routines.current_revision LEFT JOIN routine_event_cursors ON routine_event_cursors.routine_id=routines.routine_id WHERE routines.state='enabled' AND routine_revisions.schedule_kind='event' AND (routine_event_cursors.routine_id IS NULL OR routine_event_cursors.next_poll_at<=?) ORDER BY routines.created_at,routines.routine_id LIMIT ?`, now, limit)
	if err != nil {
		return due, err
	}
	defer rows.Close()
	for rows.Next() {
		var item DueEventRoutine
		var schedule, steps, bindings, spend, eventTrigger string
		var cursorRoutine, cursorSource, cursorConnection, cursorEpoch, cursorOwner, cursorRepo, cursorValue, cursorGapReason, cursorRecoveryClass, cursorRecoveryReason sql.NullString
		var cursorBaseline, cursorGeneration, cursorUpdatedAt, cursorLastPoll, cursorNextPoll, cursorRetained, cursorScanFloor, cursorGap, cursorGapAt, cursorResync, cursorRetryAfter, cursorAttempts, cursorCreated, cursorUpdated sql.NullInt64
		if err = rows.Scan(&item.Routine.RoutineID, &item.Routine.Space, &item.Routine.Name, &item.Routine.State, &item.Routine.CurrentRevision, &item.Routine.NextFireAt, &item.Routine.LastPlannedAt, &item.Routine.PausedAt, &item.Routine.DeletedAt, &item.Routine.CreatedAt, &item.Routine.UpdatedAt, &item.Revision.RoutineID, &item.Revision.Revision, &item.Revision.ScheduleKind, &schedule, &item.Revision.OriginatingAuthority, &item.Revision.CreatedBy, &item.Revision.SourceProject, &item.Revision.Cwd, &item.Revision.Prompt, &steps, &bindings, &spend, &item.Revision.CreatedAt, &eventTrigger, &cursorRoutine, &cursorSource, &cursorConnection, &cursorEpoch, &cursorOwner, &cursorRepo, &cursorValue, &cursorBaseline, &cursorGeneration, &cursorUpdatedAt, &cursorLastPoll, &cursorNextPoll, &cursorRetained, &cursorScanFloor, &cursorGap, &cursorGapReason, &cursorGapAt, &cursorResync, &cursorRecoveryClass, &cursorRetryAfter, &cursorAttempts, &cursorRecoveryReason, &cursorCreated, &cursorUpdated); err != nil {
			return due, err
		}
		item.Revision.Schedule.Weekdays = []string{}
		item.Revision.Steps = []RoutineStepSpec{}
		item.Revision.PermittedConnections = []RoutineConnectionBinding{}
		if err = json.Unmarshal([]byte(schedule), &item.Revision.Schedule); err != nil {
			return due, err
		}
		if err = json.Unmarshal([]byte(steps), &item.Revision.Steps); err != nil {
			return due, err
		}
		if err = json.Unmarshal([]byte(bindings), &item.Revision.PermittedConnections); err != nil {
			return due, err
		}
		if err = json.Unmarshal([]byte(spend), &item.Revision.SpendPolicy); err != nil {
			return due, err
		}
		if eventTrigger != "" {
			var trigger RoutineEventTrigger
			if err = json.Unmarshal([]byte(eventTrigger), &trigger); err != nil {
				return due, err
			}
			trigger.RequiredObligations = append([]string{}, trigger.RequiredObligations...)
			item.Revision.EventTrigger = &trigger
		}
		item.Revision.Schedule.Weekdays = append([]string{}, item.Revision.Schedule.Weekdays...)
		item.Revision.Steps = append([]RoutineStepSpec{}, item.Revision.Steps...)
		item.Revision.PermittedConnections = append([]RoutineConnectionBinding{}, item.Revision.PermittedConnections...)
		if cursorRoutine.Valid {
			item.HasCursor = true
			item.Cursor = RoutineEventCursor{RoutineID: cursorRoutine.String, Source: cursorSource.String, ConnectionID: cursorConnection.String, AccountEpoch: cursorEpoch.String, Owner: cursorOwner.String, Repo: cursorRepo.String, Cursor: cursorValue.String, BaselineEstablished: cursorBaseline.Int64 != 0, CursorGeneration: cursorGeneration.Int64, CursorUpdatedAt: cursorUpdatedAt.Int64, LastPollAt: cursorLastPoll.Int64, NextPollAt: cursorNextPoll.Int64, RetainedWindow: cursorRetained.Int64, ScanFloor: cursorScanFloor.Int64, ContinuityGap: cursorGap.Int64 != 0, ContinuityGapReason: cursorGapReason.String, ContinuityGapAt: cursorGapAt.Int64, ResyncCount: cursorResync.Int64, RecoveryClass: cursorRecoveryClass.String, RetryAfterAt: cursorRetryAfter.Int64, RecoveryAttempts: cursorAttempts.Int64, RecoveryReason: cursorRecoveryReason.String, CreatedAt: cursorCreated.Int64, UpdatedAt: cursorUpdated.Int64}
		}
		due = append(due, item)
	}
	return due, rows.Err()
}

// EnsureEventCursor creates the durable cursor row for an enabled event
// routine when it is missing, due immediately for first-look baseline
// establishment. An existing row is returned unchanged.
func (s *Store) EnsureEventCursor(ctx context.Context, routineID string, trigger RoutineEventTrigger, now int64) (RoutineEventCursor, error) {
	var cursor RoutineEventCursor
	if routineID == "" || now <= 0 {
		return cursor, errors.New("event cursor creation requires a routine and current time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return cursor, err
	}
	defer tx.Rollback()
	existing, err := scanEventCursorRow(ctx, tx, routineID)
	if err == nil {
		return existing, tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO routine_event_cursors(routine_id,source,connection_id,account_epoch,owner,repo,cursor,baseline_established,cursor_generation,cursor_updated_at,last_poll_at,next_poll_at,retained_window,continuity_gap,continuity_gap_reason,continuity_gap_at,resync_count,recovery_class,retry_after_at,recovery_attempts,recovery_reason,created_at,updated_at) VALUES(?,?,?,?,?,?,'',0,1,0,0,?,0,0,'',0,0,'',0,0,'',?,?) ON CONFLICT(routine_id) DO NOTHING`, routineID, trigger.Source, trigger.ConnectionID, trigger.AccountEpoch, trigger.Owner, trigger.Repo, now, now, now); err != nil {
		return cursor, err
	}
	cursor, err = scanEventCursorRow(ctx, tx, routineID)
	if err != nil {
		return cursor, err
	}
	return cursor, tx.Commit()
}

// FilterUnseenEventKeys reports which of the given event keys are not yet in
// the routine's durable dedup evidence. The polling engine uses it to skip
// already-recorded boundary events without re-screening them; the commit
// transaction re-verifies dedup exclusion under lock, so a stale answer here
// can never duplicate an occurrence.
func (s *Store) FilterUnseenEventKeys(ctx context.Context, routineID string, keys []string) (map[string]bool, error) {
	unseen := make(map[string]bool, len(keys))
	if routineID == "" {
		return unseen, errors.New("event dedup filtering requires a routine")
	}
	for _, key := range keys {
		unseen[key] = true
	}
	if len(keys) == 0 {
		return unseen, nil
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return unseen, err
	}
	defer tx.Rollback()
	for _, key := range keys {
		var existing int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_event_screenings WHERE routine_id=? AND event_key=?`, routineID, key).Scan(&existing); err != nil {
			return unseen, err
		}
		if existing != 0 {
			delete(unseen, key)
		}
	}
	return unseen, nil
}

// CaptureEventPollSnapshot reads the exact pre-poll identity that the commit
// transaction later re-verifies.
func (s *Store) CaptureEventPollSnapshot(ctx context.Context, routineID, connectionID string) (EventPollSnapshot, error) {
	var snapshot EventPollSnapshot
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return snapshot, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT state,current_revision FROM routines WHERE routine_id=?`, routineID).Scan(&snapshot.RoutineState, &snapshot.Revision)
	if err != nil {
		return snapshot, err
	}
	err = tx.QueryRowContext(ctx, `SELECT status,account_epoch FROM connections WHERE connection_id=?`, connectionID).Scan(&snapshot.ConnectionStatus, &snapshot.AccountEpoch)
	if err != nil {
		return snapshot, err
	}
	err = tx.QueryRowContext(ctx, `SELECT cursor_generation FROM routine_event_cursors WHERE routine_id=?`, routineID).Scan(&snapshot.CursorGeneration)
	if err != nil {
		return snapshot, err
	}
	snapshot.RoutineID = routineID
	snapshot.ConnectionID = connectionID
	return snapshot, tx.Commit()
}

func verifyEventPollSnapshotTx(ctx context.Context, tx *sql.Tx, snapshot EventPollSnapshot) (string, error) {
	var state string
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT state,current_revision FROM routines WHERE routine_id=?`, snapshot.RoutineID).Scan(&state, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return "routine was deleted", nil
	}
	if err != nil {
		return "", err
	}
	if state != RoutineEnabled {
		return "routine is no longer enabled", nil
	}
	if revision != snapshot.Revision {
		return "routine revision changed during the poll", nil
	}
	if snapshot.RoutineState != RoutineEnabled {
		return "routine was not enabled when the poll started", nil
	}
	var status, epoch string
	err = tx.QueryRowContext(ctx, `SELECT status,account_epoch FROM connections WHERE connection_id=?`, snapshot.ConnectionID).Scan(&status, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return "connection was removed", nil
	}
	if err != nil {
		return "", err
	}
	if status != ConnectionActive || status != snapshot.ConnectionStatus {
		return "connection state changed during the poll", nil
	}
	if epoch != snapshot.AccountEpoch {
		return "connection account epoch changed during the poll", nil
	}
	var generation int64
	err = tx.QueryRowContext(ctx, `SELECT cursor_generation FROM routine_event_cursors WHERE routine_id=?`, snapshot.RoutineID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return "event cursor was removed", nil
	}
	if err != nil {
		return "", err
	}
	if generation != snapshot.CursorGeneration {
		return "event cursor generation changed during the poll", nil
	}
	return "", nil
}

func eventPollSpaceID(ctx context.Context, tx *sql.Tx, routineID string) (int64, error) {
	return routineSpaceID(ctx, tx, routineID)
}

// CommitEventPoll atomically verifies the pre-poll snapshot and persists one
// poll outcome: screening evidence, deduplicated occurrences, cursor advance,
// continuity gap records, and the next poll time. A snapshot mismatch discards
// the entire late poll result without advancing the cursor or creating work.
func (s *Store) CommitEventPoll(ctx context.Context, commit EventPollCommit) (EventPollCommitResult, error) {
	var result EventPollCommitResult
	if commit.RoutineID == "" || commit.Now <= 0 || commit.PollSeconds <= 0 {
		return result, errors.New("event poll commit requires exact routine identity, time, and cadence")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	discard, err := verifyEventPollSnapshotTx(ctx, tx, commit.Snapshot)
	if err != nil {
		return result, err
	}
	if discard != "" {
		result.DiscardReason = discard
		return result, tx.Commit()
	}
	cursor, err := scanEventCursorRow(ctx, tx, commit.RoutineID)
	if err != nil {
		return result, err
	}
	spaceID, err := eventPollSpaceID(ctx, tx, commit.RoutineID)
	if err != nil {
		return result, err
	}
	nextPollAt := commit.Now + commit.PollSeconds*1000
	if commit.Baseline {
		if cursor.BaselineEstablished && !commit.Resync {
			result.DiscardReason = "event baseline was already established by a concurrent poll"
			return result, tx.Commit()
		}
		for _, event := range commit.Events {
			if event.EventKey == "" {
				return result, errors.New("baseline markers require exact event keys")
			}
			if event.Disposition != RoutineScreeningBaseline {
				return result, errors.New("baseline commits only record baseline-skipped marker evidence")
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO routine_event_screenings(routine_id,event_key,disposition,reason,occurrence_id,event_json,created_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(routine_id,event_key) DO NOTHING`, commit.RoutineID, event.EventKey, event.Disposition, event.Reason, "", event.EventJSON, commit.Now); err != nil {
				return result, err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE routine_event_cursors SET cursor=?,baseline_established=1,cursor_updated_at=?,last_poll_at=?,next_poll_at=?,retained_window=CASE WHEN ?>0 THEN ? ELSE retained_window END,scan_floor=?,recovery_class='',retry_after_at=0,recovery_attempts=0,recovery_reason='',updated_at=? WHERE routine_id=? AND cursor_generation=?`, commit.BaselineCursor, commit.Now, commit.Now, nextPollAt, commit.RetainedWindow, commit.RetainedWindow, commit.ScanFloor, commit.Now, commit.RoutineID, commit.Snapshot.CursorGeneration); err != nil {
			return result, err
		}
		if commit.ContinuityGap {
			if err = recordContinuityGapTx(ctx, tx, commit.RoutineID, commit.GapReason, commit.Resync, commit.Now); err != nil {
				return result, err
			}
		} else if commit.Resync {
			if _, err = tx.ExecContext(ctx, `UPDATE routine_event_cursors SET resync_count=resync_count+1 WHERE routine_id=?`, commit.RoutineID); err != nil {
				return result, err
			}
		}
		if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
			return result, err
		}
		result.Committed = true
		result.Occurrences = []string{}
		return result, tx.Commit()
	}
	if !cursor.BaselineEstablished {
		return result, errors.New("event poll commit requires an established baseline")
	}
	created := make([]string, 0)
	for _, event := range commit.Events {
		if event.EventKey == "" || event.Disposition == "" {
			return result, errors.New("polled events require exact keys and dispositions")
		}
		var existing int64
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_event_screenings WHERE routine_id=? AND event_key=?`, commit.RoutineID, event.EventKey).Scan(&existing); err != nil {
			return result, err
		}
		if existing != 0 {
			continue
		}
		occurrenceID := ""
		if event.Disposition != RoutineScreeningSuppress {
			active, pendingCount, countsErr := routineOverlapCounts(ctx, tx, commit.RoutineID)
			if countsErr != nil {
				return result, countsErr
			}
			pending, hasPending, pendingErr := pendingRoutineOccurrence(ctx, tx, commit.RoutineID)
			if pendingErr != nil {
				return result, pendingErr
			}
			if hasPending && shouldCoalesceOccurrence(active, pendingCount) {
				if _, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET coalesced_count=coalesced_count+1,updated_at=? WHERE occurrence_id=? AND state='pending'`, commit.Now, pending.OccurrenceID); err != nil {
					return result, err
				}
				occurrenceID = pending.OccurrenceID
			} else {
				occurrenceID = routineOccurrenceID(commit.RoutineID, commit.Snapshot.Revision, RoutineTriggerEvent, event.EventKey)
				occurrence := RoutineOccurrence{OccurrenceID: occurrenceID, RoutineID: commit.RoutineID, Revision: commit.Snapshot.Revision, TriggerKind: RoutineTriggerEvent, PlannedAt: commit.Now, State: RoutineOccurrencePending, DeliveryState: RoutineDeliveryPending, EventKey: event.EventKey, EventJSON: event.EventJSON, CreatedAt: commit.Now, UpdatedAt: commit.Now}
				if err = insertRoutineOccurrence(ctx, tx, spaceID, occurrence, commit.Now); err != nil {
					return result, err
				}
				if _, err = tx.ExecContext(ctx, `INSERT INTO routine_trigger_sources(routine_id,trigger_kind,source_key,occurrence_id,created_at) VALUES(?,?,?,?,?) ON CONFLICT(routine_id,trigger_kind,source_key) DO NOTHING`, commit.RoutineID, RoutineTriggerEvent, event.EventKey, occurrenceID, commit.Now); err != nil {
					return result, err
				}
			}
			created = append(created, occurrenceID)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO routine_event_screenings(routine_id,event_key,disposition,reason,occurrence_id,event_json,created_at) VALUES(?,?,?,?,?,?,?) ON CONFLICT(routine_id,event_key) DO NOTHING`, commit.RoutineID, event.EventKey, event.Disposition, event.Reason, occurrenceID, event.EventJSON, commit.Now); err != nil {
			return result, err
		}
	}
	if commit.NewCursor == "" {
		return result, errors.New("event poll commit requires an advanced cursor")
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_event_cursors SET cursor=?,cursor_updated_at=?,last_poll_at=?,next_poll_at=?,retained_window=CASE WHEN ?>0 THEN ? ELSE retained_window END,recovery_class='',retry_after_at=0,recovery_attempts=0,recovery_reason='',updated_at=? WHERE routine_id=? AND cursor_generation=?`, commit.NewCursor, commit.Now, commit.Now, nextPollAt, commit.RetainedWindow, commit.RetainedWindow, commit.Now, commit.RoutineID, commit.Snapshot.CursorGeneration); err != nil {
		return result, err
	}
	if commit.ContinuityGap {
		if err = recordContinuityGapTx(ctx, tx, commit.RoutineID, commit.GapReason, commit.Resync, commit.Now); err != nil {
			return result, err
		}
	} else if commit.Resync {
		if _, err = tx.ExecContext(ctx, `UPDATE routine_event_cursors SET resync_count=resync_count+1 WHERE routine_id=?`, commit.RoutineID); err != nil {
			return result, err
		}
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return result, err
	}
	result.Committed = true
	result.Occurrences = created
	return result, tx.Commit()
}

func recordContinuityGapTx(ctx context.Context, tx *sql.Tx, routineID, reason string, resync bool, now int64) error {
	if reason == "" {
		return errors.New("continuity gaps require an honest reason")
	}
	resyncDelta := int64(0)
	if resync {
		resyncDelta = 1
	}
	_, err := tx.ExecContext(ctx, `UPDATE routine_event_cursors SET continuity_gap=1,continuity_gap_reason=?,continuity_gap_at=?,resync_count=resync_count+? WHERE routine_id=?`, reason, now, resyncDelta, routineID)
	return err
}

// RecordEventPollRecovery persists a typed bounded poll recovery state with
// the same late-poll snapshot guard as a successful commit.
func (s *Store) RecordEventPollRecovery(ctx context.Context, routineID string, snapshot EventPollSnapshot, class string, retryAfterAt, attempts int64, reason string, now int64) (bool, error) {
	if routineID == "" || class == "" || reason == "" || now <= 0 {
		return false, errors.New("event poll recovery requires exact routine, class, reason, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	discard, err := verifyEventPollSnapshotTx(ctx, tx, snapshot)
	if err != nil {
		return false, err
	}
	if discard != "" {
		return false, tx.Commit()
	}
	nextPollAt := now + 1000
	if retryAfterAt > now {
		nextPollAt = retryAfterAt
	}
	result, err := tx.ExecContext(ctx, `UPDATE routine_event_cursors SET recovery_class=?,retry_after_at=?,recovery_attempts=?,recovery_reason=?,last_poll_at=?,next_poll_at=?,updated_at=? WHERE routine_id=? AND cursor_generation=?`, class, retryAfterAt, attempts, reason, now, nextPollAt, now, routineID, snapshot.CursorGeneration)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected != 1 {
		return false, ErrStale
	}
	spaceID, err := eventPollSpaceID(ctx, tx, routineID)
	if err != nil {
		return false, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// PauseEventRoutineFailClosed pauses an enabled event routine and records the
// honest cause in its cursor recovery evidence. Already admitted runs and
// occurrences are never cancelled.
func (s *Store) PauseEventRoutineFailClosed(ctx context.Context, routineID, reason string, now int64) error {
	if routineID == "" || reason == "" || now <= 0 {
		return errors.New("fail-closed pause requires exact routine, reason, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE routines SET state='paused',next_fire_at=0,paused_at=?,updated_at=? WHERE routine_id=? AND state='enabled'`, now, now, routineID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_event_cursors SET recovery_class=?,recovery_reason=?,updated_at=? WHERE routine_id=?`, RoutineRecoveryAuthFailure, reason, now, routineID); err != nil {
		return err
	}
	spaceID, err := eventPollSpaceID(ctx, tx, routineID)
	if err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return err
	}
	return tx.Commit()
}

// ResetEventCursorTx re-establishes first-look baseline state for rule resume
// and revision target changes. It invalidates in-flight poll snapshots through
// the generation increment and clears continuity and recovery evidence so the
// fresh baseline starts honestly from the re-enable point.
func resetEventCursorTx(ctx context.Context, tx *sql.Tx, routineID string, now int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE routine_event_cursors SET cursor='',baseline_established=0,cursor_generation=cursor_generation+1,cursor_updated_at=0,next_poll_at=?,continuity_gap=0,continuity_gap_reason='',continuity_gap_at=0,recovery_class='',retry_after_at=0,recovery_attempts=0,recovery_reason='',updated_at=? WHERE routine_id=?`, now, now, routineID)
	return err
}

// InvalidateEventCursorTx invalidates a cursor whose connection account or
// server identity no longer matches, so the rule never silently follows a
// different account.
func invalidateEventCursorTx(ctx context.Context, tx *sql.Tx, routineID string, now int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE routine_event_cursors SET cursor='',baseline_established=0,cursor_generation=cursor_generation+1,cursor_updated_at=0,recovery_class='',retry_after_at=0,recovery_attempts=0,recovery_reason='account or server replacement invalidated the event cursor',updated_at=? WHERE routine_id=?`, now, routineID)
	return err
}

// bumpEventCursorGenerationTx invalidates in-flight poll snapshots for every
// event cursor bound to a connection whose lifecycle state is changing.
func bumpEventCursorGenerationTx(ctx context.Context, tx *sql.Tx, connectionID string, now int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE routine_event_cursors SET cursor_generation=cursor_generation+1,updated_at=? WHERE connection_id=?`, now, connectionID)
	return err
}

// pauseEventRoutinesForConnectionTx fail-closed pauses enabled event routines
// bound to a connection and invalidates their cursors. Unrelated routines are
// not touched.
func pauseEventRoutinesForConnectionTx(ctx context.Context, tx *sql.Tx, connectionID, reason string, now int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT routine_revisions.routine_id,routine_revisions.event_trigger_json FROM routine_revisions JOIN routines ON routines.routine_id=routine_revisions.routine_id AND routines.current_revision=routine_revisions.revision WHERE routines.state IN ('enabled','paused','draft') AND routine_revisions.schedule_kind='event'`)
	if err != nil {
		return err
	}
	type match struct {
		routineID string
		enabled   bool
	}
	matched := make([]string, 0)
	for rows.Next() {
		var routineID, triggerJSON string
		if scanErr := rows.Scan(&routineID, &triggerJSON); scanErr != nil {
			rows.Close()
			return scanErr
		}
		if triggerJSON == "" {
			continue
		}
		var trigger RoutineEventTrigger
		if json.Unmarshal([]byte(triggerJSON), &trigger) != nil {
			continue
		}
		if trigger.ConnectionID == connectionID {
			matched = append(matched, routineID)
		}
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, routineID := range matched {
		if _, err = tx.ExecContext(ctx, `UPDATE routines SET state='paused',next_fire_at=0,paused_at=?,updated_at=? WHERE routine_id=? AND state='enabled'`, now, now, routineID); err != nil {
			return err
		}
		if err = invalidateEventCursorTx(ctx, tx, routineID, now); err != nil {
			return err
		}
		spaceID, spaceErr := eventPollSpaceID(ctx, tx, routineID)
		if spaceErr != nil {
			return spaceErr
		}
		if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
			return err
		}
	}
	return nil
}

// RearmEventPoll advances the next poll time without touching the cursor when
// a poll is skipped locally (for example while its connection is paused).
func (s *Store) RearmEventPoll(ctx context.Context, routineID string, generation, nextPollAt, now int64) error {
	if routineID == "" || generation <= 0 || nextPollAt <= 0 || now <= 0 {
		return errors.New("event poll re-arm requires exact routine, generation, and times")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE routine_event_cursors SET next_poll_at=?,updated_at=? WHERE routine_id=? AND cursor_generation=?`, nextPollAt, now, routineID, generation)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrStale
	}
	return nil
}

// SetRoutineRunRecovery moves a running routine run into typed bounded
// waiting_recovery with a persisted class, deadline, attempt count, and reason
// while leaving the failed step pending for an exact retry or operator action.
func (s *Store) SetRoutineRunRecovery(ctx context.Context, runID, stepIndex int64, class string, retryAfterAt, attempts int64, reason string, now int64) error {
	if runID <= 0 || stepIndex < 0 || class == "" || reason == "" || now <= 0 {
		return errors.New("routine run recovery requires exact run, step, class, reason, and time")
	}
	switch class {
	case RoutineRecoveryTransport, RoutineRecoveryRateLimit, RoutineRecoveryQuotaWait, RoutineRecoveryAuthFailure:
	default:
		return errors.New("unknown routine recovery class")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var stepState string
	if err = tx.QueryRowContext(ctx, `SELECT state FROM routine_steps WHERE run_id=? AND step_index=?`, runID, stepIndex).Scan(&stepState); err != nil {
		return err
	}
	if stepState != RoutineStepPending {
		return errors.New("only a pending step can enter typed recovery")
	}
	result, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state='waiting_recovery',recovery_class=?,retry_after_at=?,recovery_attempts=?,recovery_reason=?,error_text=? WHERE run_id=? AND state='running'`, class, retryAfterAt, attempts, reason, reason, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(result); err != nil {
		return err
	}
	spaceID, err := routineRunSpaceID(ctx, tx, runID)
	if err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return err
	}
	return tx.Commit()
}

// ResumeRoutineRunRecovery returns a typed-recovery run to running with its
// pending step intact so the exact step is retried once its deadline or
// operator boundary has passed.
func (s *Store) ResumeRoutineRunRecovery(ctx context.Context, runID int64, now int64) error {
	if runID <= 0 || now <= 0 {
		return errors.New("routine recovery resume requires exact identity and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state='running',recovery_class='',retry_after_at=0,recovery_reason='',error_text='',finished_at=0 WHERE run_id=? AND state='waiting_recovery' AND recovery_class IN ('transport','rate_limit','quota_wait','auth_failure')`, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(result); err != nil {
		return err
	}
	spaceID, err := routineRunSpaceID(ctx, tx, runID)
	if err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return err
	}
	return tx.Commit()
}
