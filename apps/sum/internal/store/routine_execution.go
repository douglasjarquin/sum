package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
)

type DueRoutine struct {
	Routine  Routine
	Revision RoutineRevision
}

type PlannedOccurrence struct {
	Occurrence RoutineOccurrence
	Created    bool
	Coalesced  bool
}

type ScheduledOccurrencePlan struct {
	RoutineID   string
	Revision    int64
	DueAt       int64
	Now         int64
	MissedCount int64
	NextFireAt  int64
}

func routineOccurrenceID(routineID string, revision int64, triggerKind, sourceKey string) string {
	body := routineID + "\x00" + triggerKind + "\x00" + sourceKey
	if triggerKind == RoutineTriggerSchedule {
		body += "\x00" + fmt.Sprint(revision)
	}
	digest := sha256.Sum256([]byte(body))
	return "ro_" + hex.EncodeToString(digest[:])
}

func routineDeliveryID(occurrenceID string) string {
	digest := sha256.Sum256([]byte("routine-delivery\x00" + occurrenceID))
	return "rd_" + hex.EncodeToString(digest[:])
}

func scanOccurrenceByID(ctx context.Context, tx *sql.Tx, occurrenceID string) (RoutineOccurrence, error) {
	occurrence, err := scanRoutineOccurrence(tx.QueryRowContext(ctx, `SELECT `+routineOccurrenceColumns+` FROM routine_occurrences WHERE occurrence_id=?`, occurrenceID))
	if errors.Is(err, sql.ErrNoRows) {
		return occurrence, errors.New("routine occurrence not found")
	}
	return occurrence, err
}

func mapTriggerSource(ctx context.Context, tx *sql.Tx, routineID, triggerKind, sourceKey, occurrenceID string, now int64) (string, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO routine_trigger_sources(routine_id,trigger_kind,source_key,occurrence_id,created_at) VALUES(?,?,?,?,?) ON CONFLICT(routine_id,trigger_kind,source_key) DO NOTHING`, routineID, triggerKind, sourceKey, occurrenceID, now); err != nil {
		return "", err
	}
	var existing string
	if err := tx.QueryRowContext(ctx, `SELECT occurrence_id FROM routine_trigger_sources WHERE routine_id=? AND trigger_kind=? AND source_key=?`, routineID, triggerKind, sourceKey).Scan(&existing); err != nil {
		return "", err
	}
	return existing, nil
}

func pendingRoutineOccurrence(ctx context.Context, tx *sql.Tx, routineID string) (RoutineOccurrence, bool, error) {
	occurrence, err := scanRoutineOccurrence(tx.QueryRowContext(ctx, `SELECT `+routineOccurrenceColumns+` FROM routine_occurrences WHERE routine_id=? AND state='pending' ORDER BY created_at DESC,occurrence_id DESC LIMIT 1`, routineID))
	if errors.Is(err, sql.ErrNoRows) {
		return occurrence, false, nil
	}
	if err != nil {
		return occurrence, false, err
	}
	return occurrence, true, nil
}

func routineOverlapCounts(ctx context.Context, tx *sql.Tx, routineID string) (active, pending int64, err error) {
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_runs WHERE routine_id=? AND state IN ('running','waiting_question','waiting_recovery')`, routineID).Scan(&active); err != nil {
		return 0, 0, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_occurrences WHERE routine_id=? AND state='pending'`, routineID).Scan(&pending); err != nil {
		return 0, 0, err
	}
	return active, pending, nil
}

func shouldCoalesceOccurrence(active, pending int64) bool {
	return pending > 0 && (active > 0 || pending >= 2)
}

func insertRoutineOccurrence(ctx context.Context, tx *sql.Tx, spaceID int64, occurrence RoutineOccurrence, now int64) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO routine_occurrences(`+routineOccurrenceColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, occurrence.OccurrenceID, occurrence.RoutineID, occurrence.Revision, occurrence.TriggerKind, occurrence.PlannedAt, occurrence.MissedCount, occurrence.CoalescedCount, occurrence.State, occurrence.DeliveryState, occurrence.DeliveryAt, occurrence.TaskID, occurrence.RunID, occurrence.ResultID, occurrence.ManualRequestID, occurrence.EventKey, occurrence.EventJSON, occurrence.CreatedAt, occurrence.UpdatedAt); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO routine_deliveries(delivery_id,occurrence_id,routine_id,space_id,state,attempts,last_error,delivered_at,created_at,updated_at) VALUES(?,?,?,?,?,0,'',0,?,?)`, routineDeliveryID(occurrence.OccurrenceID), occurrence.OccurrenceID, occurrence.RoutineID, spaceID, RoutineDeliveryPending, now, now)
	return err
}

func (s *Store) ListDueRoutines(ctx context.Context, now int64, limit int64) ([]DueRoutine, error) {
	due := make([]DueRoutine, 0)
	if now <= 0 || limit <= 0 {
		return due, errors.New("due routine scan requires a positive time and limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routineColumns+`,`+routineRevisionColumnsPrefixed+` FROM `+routineFrom+` JOIN routine_revisions ON routine_revisions.routine_id=routines.routine_id AND routine_revisions.revision=routines.current_revision WHERE routines.state='enabled' AND routines.next_fire_at>0 AND routines.next_fire_at<=? ORDER BY routines.next_fire_at,routines.routine_id LIMIT ?`, now, limit)
	if err != nil {
		return due, err
	}
	defer rows.Close()
	for rows.Next() {
		var item DueRoutine
		var schedule, steps, bindings, spend, eventTrigger string
		if err = rows.Scan(&item.Routine.RoutineID, &item.Routine.Space, &item.Routine.Name, &item.Routine.State, &item.Routine.CurrentRevision, &item.Routine.NextFireAt, &item.Routine.LastPlannedAt, &item.Routine.PausedAt, &item.Routine.DeletedAt, &item.Routine.CreatedAt, &item.Routine.UpdatedAt, &item.Revision.RoutineID, &item.Revision.Revision, &item.Revision.ScheduleKind, &schedule, &item.Revision.OriginatingAuthority, &item.Revision.CreatedBy, &item.Revision.SourceProject, &item.Revision.Cwd, &item.Revision.Prompt, &steps, &bindings, &spend, &item.Revision.CreatedAt, &eventTrigger); err != nil {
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
		due = append(due, item)
	}
	return due, rows.Err()
}

func advanceRoutineTx(ctx context.Context, tx *sql.Tx, routineID string, revision int64, dueAt, nextFireAt, now int64) error {
	result, err := tx.ExecContext(ctx, `UPDATE routines SET next_fire_at=?,last_planned_at=?,updated_at=? WHERE routine_id=? AND state='enabled' AND current_revision=? AND next_fire_at=?`, nextFireAt, dueAt, now, routineID, revision, dueAt)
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

func (s *Store) PlanScheduledOccurrence(ctx context.Context, plan ScheduledOccurrencePlan) (PlannedOccurrence, error) {
	var planned PlannedOccurrence
	if plan.RoutineID == "" || plan.Revision <= 0 || plan.DueAt <= 0 || plan.Now < plan.DueAt || plan.MissedCount < 0 || plan.NextFireAt < 0 {
		return planned, errors.New("scheduled occurrence planning requires exact routine identity and ordered times")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return planned, err
	}
	defer tx.Rollback()
	var state string
	var currentRevision, storedNext, spaceID int64
	err = tx.QueryRowContext(ctx, `SELECT state,current_revision,next_fire_at,space_id FROM routines WHERE routine_id=?`, plan.RoutineID).Scan(&state, &currentRevision, &storedNext, &spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return planned, errors.New("routine not found")
	}
	if err != nil {
		return planned, err
	}
	sourceKey := fmt.Sprintf("%d/%d", plan.Revision, plan.DueAt)
	if state != RoutineEnabled || currentRevision != plan.Revision || storedNext != plan.DueAt {
		var existingOccurrenceID string
		lookupErr := tx.QueryRowContext(ctx, `SELECT occurrence_id FROM routine_trigger_sources WHERE routine_id=? AND trigger_kind='schedule' AND source_key=?`, plan.RoutineID, sourceKey).Scan(&existingOccurrenceID)
		if lookupErr == nil {
			planned.Occurrence, err = scanOccurrenceByID(ctx, tx, existingOccurrenceID)
			if err != nil {
				return planned, err
			}
		} else if !errors.Is(lookupErr, sql.ErrNoRows) {
			return planned, lookupErr
		}
		return planned, tx.Commit()
	}
	active, pendingCount, err := routineOverlapCounts(ctx, tx, plan.RoutineID)
	if err != nil {
		return planned, err
	}
	pending, hasPending, err := pendingRoutineOccurrence(ctx, tx, plan.RoutineID)
	if err != nil {
		return planned, err
	}
	if hasPending && shouldCoalesceOccurrence(active, pendingCount) {
		mapped, mapErr := mapTriggerSource(ctx, tx, plan.RoutineID, RoutineTriggerSchedule, sourceKey, pending.OccurrenceID, plan.Now)
		if mapErr != nil {
			return planned, mapErr
		}
		if mapped != pending.OccurrenceID {
			return planned, errors.New("scheduled trigger source is bound to a different occurrence")
		}
		if _, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET planned_at=?,missed_count=missed_count+?,coalesced_count=coalesced_count+1,updated_at=? WHERE occurrence_id=? AND state='pending'`, plan.DueAt, plan.MissedCount, plan.Now, pending.OccurrenceID); err != nil {
			return planned, err
		}
		if err = advanceRoutineTx(ctx, tx, plan.RoutineID, plan.Revision, plan.DueAt, plan.NextFireAt, plan.Now); err != nil {
			return planned, err
		}
		if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
			return planned, err
		}
		planned.Occurrence, err = scanOccurrenceByID(ctx, tx, pending.OccurrenceID)
		if err != nil {
			return planned, err
		}
		planned.Coalesced = true
		return planned, tx.Commit()
	}
	occurrenceID := routineOccurrenceID(plan.RoutineID, plan.Revision, RoutineTriggerSchedule, sourceKey)
	occurrence := RoutineOccurrence{OccurrenceID: occurrenceID, RoutineID: plan.RoutineID, Revision: plan.Revision, TriggerKind: RoutineTriggerSchedule, PlannedAt: plan.DueAt, MissedCount: plan.MissedCount, State: RoutineOccurrencePending, DeliveryState: RoutineDeliveryPending, CreatedAt: plan.Now, UpdatedAt: plan.Now}
	if err = insertRoutineOccurrence(ctx, tx, spaceID, occurrence, plan.Now); err != nil {
		return planned, err
	}
	mapped, err := mapTriggerSource(ctx, tx, plan.RoutineID, RoutineTriggerSchedule, sourceKey, occurrenceID, plan.Now)
	if err != nil {
		return planned, err
	}
	if mapped != occurrenceID {
		return planned, errors.New("scheduled trigger source is bound to a different occurrence")
	}
	if err = advanceRoutineTx(ctx, tx, plan.RoutineID, plan.Revision, plan.DueAt, plan.NextFireAt, plan.Now); err != nil {
		return planned, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return planned, err
	}
	if err = tx.Commit(); err != nil {
		return planned, err
	}
	planned.Occurrence = occurrence
	planned.Created = true
	return planned, nil
}

func (s *Store) PlanManualOccurrence(ctx context.Context, space, routineID, manualRequestID string, now int64) (PlannedOccurrence, error) {
	var planned PlannedOccurrence
	if !validSpace(space) || routineID == "" || manualRequestID == "" || len(manualRequestID) > 256 || strings.ContainsAny(manualRequestID, "\x00\r\n") || now <= 0 {
		return planned, errors.New("manual routine runs require a space, bounded stable manual request ID, and current time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return planned, err
	}
	defer tx.Rollback()
	var state string
	var revision, spaceID int64
	err = tx.QueryRowContext(ctx, `SELECT routines.state,routines.current_revision,routines.space_id FROM routines JOIN spaces ON spaces.id=routines.space_id WHERE routines.routine_id=? AND spaces.name=?`, routineID, space).Scan(&state, &revision, &spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return planned, errors.New("routine not found")
	}
	if err != nil {
		return planned, err
	}
	if state != RoutineEnabled {
		return planned, errors.New("only an enabled routine can be run now")
	}
	var existingOccurrenceID string
	err = tx.QueryRowContext(ctx, `SELECT occurrence_id FROM routine_trigger_sources WHERE routine_id=? AND trigger_kind='manual' AND source_key=?`, routineID, manualRequestID).Scan(&existingOccurrenceID)
	if err == nil {
		planned.Occurrence, err = scanOccurrenceByID(ctx, tx, existingOccurrenceID)
		if err != nil {
			return planned, err
		}
		return planned, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return planned, err
	}
	active, pendingCount, err := routineOverlapCounts(ctx, tx, routineID)
	if err != nil {
		return planned, err
	}
	pending, hasPending, err := pendingRoutineOccurrence(ctx, tx, routineID)
	if err != nil {
		return planned, err
	}
	if hasPending && shouldCoalesceOccurrence(active, pendingCount) {
		mapped, mapErr := mapTriggerSource(ctx, tx, routineID, RoutineTriggerManual, manualRequestID, pending.OccurrenceID, now)
		if mapErr != nil {
			return planned, mapErr
		}
		if mapped != pending.OccurrenceID {
			return planned, errors.New("manual trigger source is bound to a different occurrence")
		}
		if _, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET planned_at=?,coalesced_count=coalesced_count+1,updated_at=? WHERE occurrence_id=? AND state='pending'`, now, now, pending.OccurrenceID); err != nil {
			return planned, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE routines SET updated_at=? WHERE routine_id=? AND state='enabled'`, now, routineID); err != nil {
			return planned, err
		}
		if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
			return planned, err
		}
		planned.Occurrence, err = scanOccurrenceByID(ctx, tx, pending.OccurrenceID)
		if err != nil {
			return planned, err
		}
		planned.Coalesced = true
		return planned, tx.Commit()
	}
	occurrenceID := routineOccurrenceID(routineID, revision, RoutineTriggerManual, manualRequestID)
	occurrence := RoutineOccurrence{OccurrenceID: occurrenceID, RoutineID: routineID, Revision: revision, TriggerKind: RoutineTriggerManual, PlannedAt: now, State: RoutineOccurrencePending, DeliveryState: RoutineDeliveryPending, ManualRequestID: manualRequestID, CreatedAt: now, UpdatedAt: now}
	if err = insertRoutineOccurrence(ctx, tx, spaceID, occurrence, now); err != nil {
		return planned, err
	}
	mapped, err := mapTriggerSource(ctx, tx, routineID, RoutineTriggerManual, manualRequestID, occurrenceID, now)
	if err != nil {
		return planned, err
	}
	if mapped != occurrenceID {
		return planned, errors.New("manual trigger source is bound to a different occurrence")
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routines SET updated_at=? WHERE routine_id=? AND state='enabled'`, now, routineID); err != nil {
		return planned, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return planned, err
	}
	if err = tx.Commit(); err != nil {
		return planned, err
	}
	planned.Occurrence = occurrence
	planned.Created = true
	return planned, nil
}

func (s *Store) InspectRoutineOccurrence(ctx context.Context, occurrenceID string) (RoutineOccurrence, error) {
	occurrence, err := scanRoutineOccurrence(s.db.QueryRowContext(ctx, `SELECT `+routineOccurrenceColumns+` FROM routine_occurrences WHERE occurrence_id=?`, occurrenceID))
	if errors.Is(err, sql.ErrNoRows) {
		return occurrence, errors.New("routine occurrence not found")
	}
	return occurrence, err
}

func (s *Store) ListRoutineOccurrences(ctx context.Context, routineID string, limit int64) ([]RoutineOccurrence, error) {
	occurrences := make([]RoutineOccurrence, 0)
	if routineID == "" || limit <= 0 || limit > 500 {
		return occurrences, errors.New("routine occurrence history requires a routine and bounded limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routineOccurrenceColumns+` FROM routine_occurrences WHERE routine_id=? ORDER BY planned_at DESC,created_at DESC LIMIT ?`, routineID, limit)
	if err != nil {
		return occurrences, err
	}
	defer rows.Close()
	for rows.Next() {
		occurrence, scanErr := scanRoutineOccurrence(rows)
		if scanErr != nil {
			return occurrences, scanErr
		}
		occurrences = append(occurrences, occurrence)
	}
	return occurrences, rows.Err()
}

func (s *Store) ListRoutineDeliveries(ctx context.Context, routineID string, limit int64) ([]RoutineDelivery, error) {
	deliveries := make([]RoutineDelivery, 0)
	if routineID == "" || limit <= 0 || limit > 500 {
		return deliveries, errors.New("routine delivery history requires a routine and bounded limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routineDeliveryColumns+` FROM routine_deliveries JOIN spaces ON spaces.id=routine_deliveries.space_id WHERE routine_deliveries.routine_id=? ORDER BY routine_deliveries.created_at DESC,routine_deliveries.delivery_id DESC LIMIT ?`, routineID, limit)
	if err != nil {
		return deliveries, err
	}
	defer rows.Close()
	for rows.Next() {
		delivery, scanErr := scanRoutineDelivery(rows)
		if scanErr != nil {
			return deliveries, scanErr
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries, rows.Err()
}

func (s *Store) ListPendingRoutineDeliveries(ctx context.Context, limit int64) ([]RoutineDelivery, error) {
	deliveries := make([]RoutineDelivery, 0)
	if limit <= 0 || limit > 500 {
		return deliveries, errors.New("pending routine delivery scan requires a bounded limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routineDeliveryColumns+` FROM routine_deliveries JOIN spaces ON spaces.id=routine_deliveries.space_id JOIN routine_occurrences ON routine_occurrences.occurrence_id=routine_deliveries.occurrence_id JOIN routines ON routines.routine_id=routine_deliveries.routine_id WHERE routine_deliveries.state='pending' AND routine_occurrences.state='pending' AND routines.state='enabled' ORDER BY routine_deliveries.created_at,routine_deliveries.rowid LIMIT ?`, limit)
	if err != nil {
		return deliveries, err
	}
	defer rows.Close()
	for rows.Next() {
		delivery, scanErr := scanRoutineDelivery(rows)
		if scanErr != nil {
			return deliveries, scanErr
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries, rows.Err()
}

func failRoutineAdmissionTx(ctx context.Context, tx *sql.Tx, occurrenceID, routineID string, spaceID int64, now int64, cause error) error {
	if _, err := tx.ExecContext(ctx, `UPDATE routine_deliveries SET state='failed',attempts=attempts+1,last_error=?,updated_at=? WHERE occurrence_id=? AND state='pending'`, cause.Error(), now, occurrenceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='failed',delivery_state='failed',updated_at=? WHERE occurrence_id=? AND state='pending'`, now, occurrenceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE routines SET state='paused',next_fire_at=0,paused_at=?,updated_at=? WHERE routine_id=? AND state='enabled'`, now, now, routineID); err != nil {
		return err
	}
	return appendUpdate(ctx, tx, spaceID, "routine")
}

func (s *Store) AdmitRoutineOccurrence(ctx context.Context, occurrenceID string, now int64) (RoutineRun, bool, error) {
	var run RoutineRun
	if occurrenceID == "" || now <= 0 {
		return run, false, errors.New("routine admission requires an occurrence and current time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return run, false, err
	}
	defer tx.Rollback()
	occurrence, err := scanOccurrenceByID(ctx, tx, occurrenceID)
	if err != nil {
		return run, false, err
	}
	if occurrence.State != RoutineOccurrencePending {
		if occurrence.RunID != 0 {
			run, err = scanRoutineRun(tx.QueryRowContext(ctx, `SELECT `+routineRunColumns+` FROM routine_runs WHERE run_id=?`, occurrence.RunID))
			return run, false, err
		}
		return run, false, tx.Commit()
	}
	routine, err := scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=?`, occurrence.RoutineID))
	if err != nil {
		return run, false, err
	}
	if routine.State != RoutineEnabled {
		return run, false, tx.Commit()
	}
	if occurrence.Revision != routine.CurrentRevision {
		if _, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='skipped',delivery_state='failed',updated_at=? WHERE occurrence_id=? AND state='pending'`, now, occurrence.OccurrenceID); err != nil {
			return run, false, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE routine_deliveries SET state='failed',last_error='routine revision changed before admission',updated_at=? WHERE occurrence_id=? AND state='pending'`, now, occurrence.OccurrenceID); err != nil {
			return run, false, err
		}
		spaceID, spaceErr := routineSpaceID(ctx, tx, occurrence.RoutineID)
		if spaceErr != nil {
			return run, false, spaceErr
		}
		if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
			return run, false, err
		}
		return run, false, tx.Commit()
	}
	revision, err := scanOptionalRoutineRevision(ctx, tx, occurrence.RoutineID, occurrence.Revision)
	if err != nil {
		return run, false, err
	}
	spaceID, err := routineSpaceID(ctx, tx, occurrence.RoutineID)
	if err != nil {
		return run, false, err
	}
	if err = validateRoutineBindingsTx(ctx, tx, revision, now); err != nil {
		if errors.Is(err, ErrRoutineBindingInvalid) {
			if failErr := failRoutineAdmissionTx(ctx, tx, occurrenceID, occurrence.RoutineID, spaceID, now, err); failErr != nil {
				return run, false, failErr
			}
			if commitErr := tx.Commit(); commitErr != nil {
				return run, false, commitErr
			}
		}
		return run, false, err
	}
	var active int64
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM routine_runs WHERE routine_id=? AND state IN ('running','waiting_question','waiting_recovery')`, occurrence.RoutineID).Scan(&active); err != nil {
		return run, false, err
	}
	if active != 0 {
		return run, false, tx.Commit()
	}
	title := "Routine " + routine.Name + " · " + occurrence.OccurrenceID
	if len(title) > 256 {
		title = title[:256]
	}
	fingerprintDigest := sha256.Sum256([]byte(occurrence.OccurrenceID))
	if err = claimRequest(ctx, tx, spaceID, "routine-occurrence:"+occurrence.OccurrenceID, "create-task", "on-request\n"+title+"\x00"+hex.EncodeToString(fingerprintDigest[:])); err != nil {
		return run, false, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO work_tasks(space_id,title,lifecycle,activity,start_policy,started_at) VALUES(?,?,'active','running','on-request',?)`, spaceID, title, now)
	if err != nil {
		return run, false, err
	}
	taskID, err := result.LastInsertId()
	if err != nil {
		return run, false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO work_requests(space_id,request_id,task_id) VALUES(?,?,?)`, spaceID, "routine-occurrence:"+occurrence.OccurrenceID, taskID); err != nil {
		return run, false, err
	}
	if err = noteBoard(ctx, tx, taskID); err != nil {
		return run, false, err
	}
	result, err = tx.ExecContext(ctx, `INSERT INTO routine_runs(occurrence_id,routine_id,revision,task_id,state,current_step_index,pending_question_id,result_id,error_text,started_at,finished_at) VALUES(?,?,?,?,'running',0,'',0,'',?,0)`, occurrence.OccurrenceID, occurrence.RoutineID, occurrence.Revision, taskID, now)
	if err != nil {
		return run, false, err
	}
	runID, err := result.LastInsertId()
	if err != nil {
		return run, false, err
	}
	for index, stepSpec := range revision.Steps {
		idempotencyKey := fmt.Sprintf("routine:%d:step:%s", runID, stepSpec.StepID)
		if len(idempotencyKey) > 256 {
			return run, false, errors.New("routine step idempotency key exceeds the action boundary")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO routine_steps(`+routineStepColumns+`) VALUES(?,?,?,?,'pending','',?,'{}','{}','',0,?,?,'')`, runID, index, stepSpec.StepID, stepSpec.Kind, idempotencyKey, now, now); err != nil {
			return run, false, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='admitted',delivery_state='delivered',delivery_at=?,task_id=?,run_id=?,updated_at=? WHERE occurrence_id=? AND state='pending'`, now, taskID, runID, now, occurrence.OccurrenceID); err != nil {
		return run, false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_deliveries SET state='delivered',attempts=attempts+1,last_error='',delivered_at=?,updated_at=? WHERE occurrence_id=? AND state='pending'`, now, now, occurrence.OccurrenceID); err != nil {
		return run, false, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return run, false, err
	}
	if err = tx.Commit(); err != nil {
		return run, false, err
	}
	run = RoutineRun{RunID: runID, OccurrenceID: occurrence.OccurrenceID, RoutineID: occurrence.RoutineID, Revision: occurrence.Revision, TaskID: taskID, State: RoutineRunRunning, StartedAt: now}
	return run, true, nil
}

func (s *Store) InspectRoutineRunInSpace(ctx context.Context, space string, runID int64) (RoutineRunDetail, error) {
	detail, err := s.InspectRoutineRun(ctx, runID)
	if err != nil {
		return detail, err
	}
	if !validSpace(space) {
		return RoutineRunDetail{}, errors.New("routine run inspection requires a valid space")
	}
	var actual string
	err = s.db.QueryRowContext(ctx, `SELECT spaces.name FROM routines JOIN spaces ON spaces.id=routines.space_id WHERE routines.routine_id=?`, detail.Run.RoutineID).Scan(&actual)
	if err != nil {
		return RoutineRunDetail{}, err
	}
	if actual != space {
		return RoutineRunDetail{}, errors.New("routine run not found")
	}
	return detail, nil
}

func (s *Store) InspectRoutineRun(ctx context.Context, runID int64) (RoutineRunDetail, error) {
	detail := RoutineRunDetail{Steps: make([]RoutineStep, 0)}
	if runID <= 0 {
		return detail, errors.New("routine run ID is required")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return detail, err
	}
	defer tx.Rollback()
	detail.Run, err = scanRoutineRun(tx.QueryRowContext(ctx, `SELECT `+routineRunColumns+` FROM routine_runs WHERE run_id=?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return detail, errors.New("routine run not found")
	}
	if err != nil {
		return detail, err
	}
	detail.Routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=?`, detail.Run.RoutineID))
	if err != nil {
		return detail, err
	}
	detail.Revision, err = scanOptionalRoutineRevision(ctx, tx, detail.Run.RoutineID, detail.Run.Revision)
	if err != nil {
		return detail, err
	}
	detail.Occurrence, err = scanOccurrenceByID(ctx, tx, detail.Run.OccurrenceID)
	if err != nil {
		return detail, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+routineStepColumns+` FROM routine_steps WHERE run_id=? ORDER BY step_index`, runID)
	if err != nil {
		return detail, err
	}
	for rows.Next() {
		step, scanErr := scanRoutineStep(rows)
		if scanErr != nil {
			rows.Close()
			return detail, scanErr
		}
		detail.Steps = append(detail.Steps, step)
	}
	if err = rows.Close(); err != nil {
		return detail, err
	}
	if err = rows.Err(); err != nil {
		return detail, err
	}
	return detail, tx.Commit()
}

func (s *Store) ListRoutineRuns(ctx context.Context, routineID string, limit int64) ([]RoutineRun, error) {
	runs := make([]RoutineRun, 0)
	if routineID == "" || limit <= 0 || limit > 500 {
		return runs, errors.New("routine run history requires a routine and bounded limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routineRunColumns+` FROM routine_runs WHERE routine_id=? ORDER BY run_id DESC LIMIT ?`, routineID, limit)
	if err != nil {
		return runs, err
	}
	defer rows.Close()
	for rows.Next() {
		run, scanErr := scanRoutineRun(rows)
		if scanErr != nil {
			return runs, scanErr
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) ListRunnableRoutineRuns(ctx context.Context, now, limit int64) ([]RoutineRun, error) {
	runs := make([]RoutineRun, 0)
	if limit <= 0 || limit > 500 {
		return runs, errors.New("runnable routine scan requires a bounded limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routineRunColumns+` FROM routine_runs WHERE state='running' OR (state='waiting_question' AND pending_question_id!='' AND EXISTS (SELECT 1 FROM provider_questions WHERE provider_questions.question_id=routine_runs.pending_question_id AND provider_questions.state='allowed' AND provider_questions.settlement_receipt_ref!='')) OR (state='waiting_recovery' AND recovery_class='' AND EXISTS (SELECT 1 FROM routine_steps JOIN action_intents ON action_intents.action_call_id=routine_steps.action_call_id WHERE routine_steps.run_id=routine_runs.run_id AND routine_steps.state='uncertain' AND action_intents.state IN ('confirmed','failed'))) OR ((state='waiting_recovery' AND recovery_class IN ('transport','rate_limit','quota_wait','admission_wait','auth_failure') AND retry_after_at>0 AND retry_after_at<=?) OR (state='waiting_recovery' AND recovery_class='settlement_proof')) ORDER BY run_id LIMIT ?`, now, limit)
	if err != nil {
		return runs, err
	}
	defer rows.Close()
	for rows.Next() {
		run, scanErr := scanRoutineRun(rows)
		if scanErr != nil {
			return runs, scanErr
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func requireExactlyOneRow(result sql.Result) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrStale
	}
	return nil
}

func routineRunSpaceID(ctx context.Context, tx *sql.Tx, runID int64) (int64, error) {
	var spaceID int64
	err := tx.QueryRowContext(ctx, `SELECT routines.space_id FROM routine_runs JOIN routines ON routines.routine_id=routine_runs.routine_id WHERE routine_runs.run_id=?`, runID).Scan(&spaceID)
	return spaceID, err
}

func (s *Store) MarkRoutineStepDispatched(ctx context.Context, runID, stepIndex int64, idempotencyKey string, now int64) error {
	if runID <= 0 || stepIndex < 0 || idempotencyKey == "" || now <= 0 {
		return errors.New("routine step dispatch requires exact identity, idempotency key, and time")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE routine_steps SET dispatched_at=?,idempotency_key=?,updated_at=? WHERE run_id=? AND step_index=? AND state='pending' AND (idempotency_key='' OR idempotency_key=?)`, now, idempotencyKey, now, runID, stepIndex, idempotencyKey)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 1 {
		return nil
	}
	var state, existing string
	err = s.db.QueryRowContext(ctx, `SELECT state,idempotency_key FROM routine_steps WHERE run_id=? AND step_index=?`, runID, stepIndex).Scan(&state, &existing)
	if err == nil && state == RoutineStepPending && existing == idempotencyKey {
		return nil
	}
	return ErrStale
}

func (s *Store) RecordRoutineStepAction(ctx context.Context, runID, stepIndex int64, actionCallID string, now int64) error {
	if runID <= 0 || stepIndex < 0 || actionCallID == "" || now <= 0 {
		return errors.New("routine step action recording requires exact identity and time")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE routine_steps SET action_call_id=?,updated_at=? WHERE run_id=? AND step_index=? AND state IN ('pending','waiting_question','uncertain') AND (action_call_id='' OR action_call_id=?)`, actionCallID, now, runID, stepIndex, actionCallID)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 1 {
		return nil
	}
	var existing string
	err = s.db.QueryRowContext(ctx, `SELECT action_call_id FROM routine_steps WHERE run_id=? AND step_index=?`, runID, stepIndex).Scan(&existing)
	if err == nil && existing == actionCallID {
		return nil
	}
	return ErrStale
}

func (s *Store) CompleteRoutineStep(ctx context.Context, runID, stepIndex int64, output, receipt jsontext.Value, actionCallID string, now int64) error {
	if runID <= 0 || stepIndex < 0 || now <= 0 {
		return errors.New("routine step completion requires exact identity and time")
	}
	if len(output) == 0 {
		output = jsontext.Value(`{}`)
	}
	if len(receipt) == 0 {
		receipt = jsontext.Value(`{}`)
	}
	if !output.IsValid() || !receipt.IsValid() {
		return errors.New("routine step output and receipt must be valid JSON")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE routine_steps SET state='completed',action_call_id=?,output_json=?,receipt_json=?,error_text='',updated_at=? WHERE run_id=? AND step_index=? AND state='pending'`, actionCallID, output.String(), receipt.String(), now, runID, stepIndex)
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
	runUpdate, err := tx.ExecContext(ctx, `UPDATE routine_runs SET current_step_index=CASE WHEN current_step_index<? THEN ? ELSE current_step_index END WHERE run_id=? AND state='running'`, stepIndex+1, stepIndex+1, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(runUpdate); err != nil {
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

func (s *Store) SetRoutineStepWaitingQuestion(ctx context.Context, runID, stepIndex int64, questionID, actionCallID string, now int64) error {
	if runID <= 0 || stepIndex < 0 || questionID == "" || now <= 0 {
		return errors.New("routine question wait requires exact run, step, question, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE routine_steps SET state='waiting_question',action_call_id=?,settlement_question_id=?,updated_at=? WHERE run_id=? AND step_index=? AND state='pending'`, actionCallID, questionID, now, runID, stepIndex)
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
	runUpdate, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state='waiting_question',pending_question_id=?,error_text='',finished_at=0 WHERE run_id=? AND state='running'`, questionID, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(runUpdate); err != nil {
		return err
	}
	occurrenceUpdate, err := tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='waiting_question',updated_at=? WHERE occurrence_id=(SELECT occurrence_id FROM routine_runs WHERE run_id=?) AND state='admitted'`, now, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(occurrenceUpdate); err != nil {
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

func (s *Store) ResumeRoutineStepAfterQuestion(ctx context.Context, runID, stepIndex int64, questionID string, now int64) error {
	if runID <= 0 || stepIndex < 0 || questionID == "" || now <= 0 {
		return errors.New("routine question resume requires exact run, step, question, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state, receiptRef string
	if err = tx.QueryRowContext(ctx, `SELECT state,settlement_receipt_ref FROM provider_questions WHERE question_id=?`, questionID).Scan(&state, &receiptRef); err != nil {
		return err
	}
	if state != "allowed" {
		return errors.New("provider question is not allowed")
	}
	if receiptRef == "" {
		return errors.New("provider question is an unproven pre-upgrade local decision; explicitly reconcile it before resuming")
	}
	result, err := tx.ExecContext(ctx, `UPDATE routine_steps SET state='pending',updated_at=? WHERE run_id=? AND step_index=? AND state='waiting_question'`, now, runID, stepIndex)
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
	runUpdate, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state='running',pending_question_id='',error_text='',finished_at=0 WHERE run_id=? AND state='waiting_question' AND pending_question_id=?`, runID, questionID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(runUpdate); err != nil {
		return err
	}
	occurrenceUpdate, err := tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='admitted',updated_at=? WHERE occurrence_id=(SELECT occurrence_id FROM routine_runs WHERE run_id=?) AND state='waiting_question'`, now, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(occurrenceUpdate); err != nil {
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

func (s *Store) SetRoutineStepUncertain(ctx context.Context, runID, stepIndex int64, actionCallID, errorText string, now int64) error {
	if runID <= 0 || stepIndex < 0 || errorText == "" || now <= 0 {
		return errors.New("routine uncertainty requires exact run, step, error, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stepUpdate, err := tx.ExecContext(ctx, `UPDATE routine_steps SET state='uncertain',action_call_id=?,error_text=?,updated_at=? WHERE run_id=? AND step_index=? AND state IN ('pending','waiting_question')`, actionCallID, errorText, now, runID, stepIndex)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(stepUpdate); err != nil {
		return err
	}
	runUpdate, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state='waiting_recovery',error_text=?,finished_at=0 WHERE run_id=? AND state IN ('running','waiting_question')`, errorText, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(runUpdate); err != nil {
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

func (s *Store) MarkRoutineStepFailed(ctx context.Context, runID, stepIndex int64, errorText string, now int64) error {
	if runID <= 0 || stepIndex < 0 || errorText == "" || now <= 0 {
		return errors.New("routine step failure requires exact run, step, error, and time")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE routine_steps SET state='failed',error_text=?,updated_at=? WHERE run_id=? AND step_index=? AND state IN ('pending','waiting_question','uncertain') AND EXISTS (SELECT 1 FROM routine_runs WHERE routine_runs.run_id=routine_steps.run_id AND routine_runs.state IN ('running','waiting_question','waiting_recovery'))`, errorText, now, runID, stepIndex)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 1 {
		return nil
	}
	var state, existingError string
	if scanErr := s.db.QueryRowContext(ctx, `SELECT state,error_text FROM routine_steps WHERE run_id=? AND step_index=?`, runID, stepIndex).Scan(&state, &existingError); scanErr == nil && state == RoutineStepFailed && existingError == errorText {
		return nil
	}
	return ErrStale
}

func (s *Store) CompleteRecoveredRoutineStep(ctx context.Context, runID, stepIndex int64, actionCallID string, output, receipt jsontext.Value, now int64) error {
	if runID <= 0 || stepIndex < 0 || actionCallID == "" || now <= 0 {
		return errors.New("routine recovery completion requires exact run, step, action, and time")
	}
	if len(output) == 0 {
		output = jsontext.Value(`{}`)
	}
	if len(receipt) == 0 {
		receipt = jsontext.Value(`{}`)
	}
	if !output.IsValid() || !receipt.IsValid() {
		return errors.New("recovered routine step output and receipt must be valid JSON")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var intentState string
	if err = tx.QueryRowContext(ctx, `SELECT state FROM action_intents WHERE action_call_id=?`, actionCallID).Scan(&intentState); err != nil {
		return err
	}
	if intentState != "confirmed" {
		return errors.New("only a confirmed uncertain write can complete a recovering routine step")
	}
	stepUpdate, err := tx.ExecContext(ctx, `UPDATE routine_steps SET state='completed',output_json=?,receipt_json=?,error_text='',updated_at=? WHERE run_id=? AND step_index=? AND state='uncertain' AND action_call_id=?`, output.String(), receipt.String(), now, runID, stepIndex, actionCallID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(stepUpdate); err != nil {
		return err
	}
	runUpdate, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state='running',error_text='',finished_at=0,current_step_index=CASE WHEN current_step_index<? THEN ? ELSE current_step_index END WHERE run_id=? AND state='waiting_recovery'`, stepIndex+1, stepIndex+1, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(runUpdate); err != nil {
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

func (s *Store) FailRoutineRun(ctx context.Context, runID, stepIndex int64, errorText string, now int64) error {
	if runID <= 0 || stepIndex < -1 || errorText == "" || now <= 0 {
		return errors.New("routine run failure requires exact run, error evidence, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run, err := scanRoutineRun(tx.QueryRowContext(ctx, `SELECT `+routineRunColumns+` FROM routine_runs WHERE run_id=?`, runID))
	if err != nil {
		return err
	}
	if stepIndex >= 0 {
		var stepState, existingError string
		if err = tx.QueryRowContext(ctx, `SELECT state,error_text FROM routine_steps WHERE run_id=? AND step_index=?`, runID, stepIndex).Scan(&stepState, &existingError); err != nil {
			return err
		}
		switch stepState {
		case RoutineStepPending, RoutineStepWaitingQuestion, RoutineStepUncertain:
			stepUpdate, execErr := tx.ExecContext(ctx, `UPDATE routine_steps SET state='failed',error_text=?,updated_at=? WHERE run_id=? AND step_index=? AND state=?`, errorText, now, runID, stepIndex, stepState)
			if execErr != nil {
				return execErr
			}
			if err = requireExactlyOneRow(stepUpdate); err != nil {
				return err
			}
		case RoutineStepFailed:
			if existingError != errorText {
				return ErrStale
			}
		case RoutineStepCompleted:
		default:
			return errors.New("routine step journal state is unknown")
		}
	}
	spaceID, err := routineRunSpaceID(ctx, tx, runID)
	if err != nil {
		return err
	}
	runUpdate, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state='failed',pending_question_id='',error_text=?,finished_at=? WHERE run_id=? AND state IN ('running','waiting_question','waiting_recovery')`, errorText, now, runID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(runUpdate); err != nil {
		return err
	}
	occurrenceUpdate, err := tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='failed',updated_at=? WHERE occurrence_id=? AND state IN ('admitted','waiting_question')`, now, run.OccurrenceID)
	if err != nil {
		return err
	}
	if err = requireExactlyOneRow(occurrenceUpdate); err != nil {
		return err
	}
	evidence := errorText
	if len(evidence) > 512 {
		evidence = evidence[:512]
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='done',activity='idle',closed_at=?,closure_authority=?,closure_evidence=?,revision=revision+1 WHERE id=? AND lifecycle='active'`, now, "routine:"+run.RoutineID, evidence, run.TaskID); err != nil {
		return err
	}
	if err = noteBoard(ctx, tx, run.TaskID); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) FinishRoutineRun(ctx context.Context, runID int64, state, markdown, errorText string, now int64) error {
	if runID <= 0 || now <= 0 {
		return errors.New("routine run completion requires exact identity and time")
	}
	if state != RoutineRunCompleted && state != RoutineRunFailed && state != RoutineRunCancelled {
		return errors.New("routine run final state must be completed, failed, or cancelled")
	}
	if state == RoutineRunCompleted && strings.TrimSpace(markdown) == "" {
		return errors.New("completed routine runs require result markdown")
	}
	if state != RoutineRunCompleted && errorText == "" {
		return errors.New("unfinished routine runs require error evidence")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run, err := scanRoutineRun(tx.QueryRowContext(ctx, `SELECT `+routineRunColumns+` FROM routine_runs WHERE run_id=?`, runID))
	if err != nil {
		return err
	}
	spaceID, err := routineRunSpaceID(ctx, tx, runID)
	if err != nil {
		return err
	}
	resultID := int64(0)
	if state == RoutineRunCompleted {
		var result sql.Result
		result, err = tx.ExecContext(ctx, `INSERT INTO results(space_id,kind,content,origin,artifact_host,artifact_path,revision) VALUES(?,?,?,?,?,?,1)`, spaceID, "markdown", markdown, fmt.Sprintf("routine:%s:run:%d", run.RoutineID, runID), "", "")
		if err != nil {
			return err
		}
		resultID, err = result.LastInsertId()
		if err != nil {
			return err
		}
	}
	occurrenceState := RoutineOccurrenceCompleted
	if state == RoutineRunFailed {
		occurrenceState = RoutineOccurrenceFailed
	} else if state == RoutineRunCancelled {
		occurrenceState = RoutineOccurrenceCancelled
	}
	update, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state=?,pending_question_id='',result_id=?,error_text=?,finished_at=? WHERE run_id=? AND state IN ('running','waiting_question','waiting_recovery')`, state, resultID, errorText, now, runID)
	if err != nil {
		return err
	}
	affected, err := update.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET state=?,result_id=?,updated_at=? WHERE occurrence_id=?`, occurrenceState, resultID, now, run.OccurrenceID); err != nil {
		return err
	}
	evidence := fmt.Sprintf("routine-run:%d", runID)
	if resultID != 0 {
		evidence = fmt.Sprintf("routine-run:%d:result:%d", runID, resultID)
	} else if errorText != "" {
		evidence = errorText
		if len(evidence) > 512 {
			evidence = evidence[:512]
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='done',activity='idle',closed_at=?,closure_authority=?,closure_evidence=?,revision=revision+1 WHERE id=? AND lifecycle='active'`, now, "routine:"+run.RoutineID, evidence, run.TaskID); err != nil {
		return err
	}
	if err = noteBoard(ctx, tx, run.TaskID); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CancelRoutineRun(ctx context.Context, runID, now int64) (RoutineRun, error) {
	var run RoutineRun
	if runID <= 0 || now <= 0 {
		return run, errors.New("routine run cancellation requires exact identity and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return run, err
	}
	defer tx.Rollback()
	run, err = scanRoutineRun(tx.QueryRowContext(ctx, `SELECT `+routineRunColumns+` FROM routine_runs WHERE run_id=?`, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return run, errors.New("routine run not found")
	}
	if err != nil {
		return run, err
	}
	if run.State == RoutineRunCancelled {
		return run, tx.Commit()
	}
	if run.State != RoutineRunWaitingQuestion && run.State != RoutineRunWaitingRecovery {
		return run, errors.New("only a run stopped at a provider question or recovery boundary can be cancelled safely")
	}
	spaceID, err := routineRunSpaceID(ctx, tx, runID)
	if err != nil {
		return run, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE routine_runs SET state='cancelled',pending_question_id='',error_text='cancelled by user',finished_at=? WHERE run_id=? AND state IN ('waiting_question','waiting_recovery')`, now, runID)
	if err != nil {
		return run, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return run, err
	}
	if affected != 1 {
		return run, ErrStale
	}
	questionInvalidations := int64(0)
	if run.PendingQuestionID != "" {
		questionResult, questionErr := tx.ExecContext(ctx, `UPDATE provider_questions SET state='invalidated',updated_at=? WHERE question_id=? AND state IN ('pending','settling','uncertain')`, now, run.PendingQuestionID)
		if questionErr != nil {
			return run, questionErr
		}
		questionInvalidations, err = questionResult.RowsAffected()
		if err != nil {
			return run, err
		}
	}
	result, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='cancelled',updated_at=? WHERE occurrence_id=? AND state IN ('waiting_question','admitted')`, now, run.OccurrenceID)
	if err != nil {
		return run, err
	}
	affected, err = result.RowsAffected()
	if err != nil {
		return run, err
	}
	if affected != 1 {
		return run, ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='done',activity='idle',closed_at=?,closure_authority=?,closure_evidence=?,revision=revision+1 WHERE id=? AND lifecycle='active'`, now, "routine:"+run.RoutineID, "cancelled by user", run.TaskID); err != nil {
		return run, err
	}
	if err = noteBoard(ctx, tx, run.TaskID); err != nil {
		return run, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return run, err
	}
	if questionInvalidations != 0 {
		if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
			return run, err
		}
	}
	if err = tx.Commit(); err != nil {
		return run, err
	}
	run.State = RoutineRunCancelled
	run.PendingQuestionID = ""
	run.ErrorText = "cancelled by user"
	run.FinishedAt = now
	return run, nil
}
