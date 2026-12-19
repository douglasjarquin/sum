package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"uuid"
)

func explicitRoutineSlices(spec RoutineSpec) error {
	if spec.Steps == nil || spec.PermittedConnections == nil || spec.Schedule.Weekdays == nil {
		return errors.New("routine steps, permitted connections, and schedule weekdays must be explicit JSON slices")
	}
	return nil
}

func routineFingerprint(spec RoutineSpec) (string, error) {
	body, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

func reviseRoutineFingerprint(routineID string, expectedRevision int64, spec RoutineSpec) (string, error) {
	body, err := json.Marshal(struct {
		RoutineID        string      `json:"routine_id"`
		ExpectedRevision int64       `json:"expected_revision"`
		Spec             RoutineSpec `json:"spec"`
	}{RoutineID: routineID, ExpectedRevision: expectedRevision, Spec: spec})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

func insertRoutineRevision(ctx context.Context, tx *sql.Tx, routineID string, revisionNumber int64, spec RoutineSpec, now int64) error {
	schedule, steps, bindings, spend, eventTrigger, err := routineSpecJSON(spec)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO routine_revisions(`+routineRevisionColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, routineID, revisionNumber, spec.ScheduleKind, schedule, spec.OriginatingAuthority, spec.CreatedBy, spec.SourceProject, spec.Cwd, spec.Prompt, steps, bindings, spend, now, eventTrigger)
	return err
}

func (s *Store) CreateRoutine(ctx context.Context, space, requestID string, input RoutineSpec, now int64) (Routine, RoutineRevision, error) {
	var routine Routine
	var revision RoutineRevision
	if !validSpace(space) || requestID == "" || now <= 0 {
		return routine, revision, errors.New("routine creation requires a space, request ID, and current time")
	}
	if err := explicitRoutineSlices(input); err != nil {
		return routine, revision, err
	}
	fingerprint, err := routineFingerprint(input)
	if err != nil {
		return routine, revision, err
	}
	spec := normalizeRoutineSpec(input, now)
	if err := validateRoutineSpec(spec); err != nil {
		return routine, revision, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routine, revision, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return routine, revision, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "create-routine", fingerprint); err != nil {
		return routine, revision, err
	}
	var existingRoutineID string
	var existingRevision int64
	err = tx.QueryRowContext(ctx, `SELECT routine_id,revision FROM routine_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existingRoutineID, &existingRevision)
	if err == nil {
		routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=?`, existingRoutineID))
		if err != nil {
			return routine, revision, err
		}
		revision, err = scanOptionalRoutineRevision(ctx, tx, existingRoutineID, existingRevision)
		if err != nil {
			return routine, revision, err
		}
		return routine, revision, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return routine, revision, err
	}
	routineID := "rt_" + uuid.NewV7().String()
	routine = Routine{RoutineID: routineID, Space: space, Name: spec.Name, State: RoutineDraft, CurrentRevision: 1, CreatedAt: now, UpdatedAt: now}
	if _, err = tx.ExecContext(ctx, `INSERT INTO routines(routine_id,space_id,name,state,current_revision,next_fire_at,last_planned_at,paused_at,deleted_at,created_at,updated_at) VALUES(?,?,?,?,1,0,0,0,0,?,?)`, routineID, spaceID, spec.Name, RoutineDraft, now, now); err != nil {
		return routine, revision, err
	}
	if err = insertRoutineRevision(ctx, tx, routineID, 1, spec, now); err != nil {
		return routine, revision, err
	}
	revision = RoutineRevision{RoutineID: routineID, Revision: 1, ScheduleKind: spec.ScheduleKind, Schedule: spec.Schedule, EventTrigger: spec.EventTrigger, Steps: spec.Steps, PermittedConnections: spec.PermittedConnections}
	if err = validateRoutineBindingsTx(ctx, tx, revision, now); err != nil {
		return routine, revision, err
	}
	if err = validateEventTriggerTx(ctx, tx, revision, now); err != nil {
		return routine, revision, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO routine_requests(space_id,request_id,routine_id,revision) VALUES(?,?,?,1)`, spaceID, requestID, routineID); err != nil {
		return routine, revision, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return routine, revision, err
	}
	if err = tx.Commit(); err != nil {
		return routine, revision, err
	}
	revision = RoutineRevision{RoutineID: routineID, Revision: 1, ScheduleKind: spec.ScheduleKind, Schedule: spec.Schedule, EventTrigger: spec.EventTrigger, OriginatingAuthority: spec.OriginatingAuthority, CreatedBy: spec.CreatedBy, SourceProject: spec.SourceProject, Cwd: spec.Cwd, Prompt: spec.Prompt, Steps: append([]RoutineStepSpec{}, spec.Steps...), PermittedConnections: append([]RoutineConnectionBinding{}, spec.PermittedConnections...), SpendPolicy: spec.SpendPolicy, CreatedAt: now}
	return routine, revision, nil
}

func (s *Store) ReviseRoutine(ctx context.Context, space, requestID, routineID string, expectedRevision int64, input RoutineSpec, now int64) (Routine, RoutineRevision, error) {
	var routine Routine
	var revision RoutineRevision
	if !validSpace(space) || requestID == "" || routineID == "" || expectedRevision <= 0 || now <= 0 {
		return routine, revision, errors.New("routine revision requires space, request, routine, expected revision, and time")
	}
	if err := explicitRoutineSlices(input); err != nil {
		return routine, revision, err
	}
	fingerprint, err := reviseRoutineFingerprint(routineID, expectedRevision, input)
	if err != nil {
		return routine, revision, err
	}
	spec := normalizeRoutineSpec(input, now)
	if err := validateRoutineSpec(spec); err != nil {
		return routine, revision, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routine, revision, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return routine, revision, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "revise-routine", fingerprint); err != nil {
		return routine, revision, err
	}
	var mappedRoutine string
	err = tx.QueryRowContext(ctx, `SELECT routine_id,revision FROM routine_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&mappedRoutine, &revision.Revision)
	if err == nil {
		if mappedRoutine != routineID {
			return routine, revision, ErrConflict
		}
		routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=?`, routineID))
		if err != nil {
			return routine, revision, err
		}
		revision, err = scanOptionalRoutineRevision(ctx, tx, routineID, revision.Revision)
		if err != nil {
			return routine, revision, err
		}
		return routine, revision, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return routine, revision, err
	}
	routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` JOIN spaces AS routine_spaces_check ON routine_spaces_check.id=routines.space_id WHERE routines.routine_id=? AND routine_spaces_check.name=?`, routineID, space))
	if errors.Is(err, sql.ErrNoRows) {
		return routine, revision, errors.New("routine not found")
	}
	if err != nil {
		return routine, revision, err
	}
	if routine.State == RoutineDeleted {
		return routine, revision, errors.New("deleted routines cannot be revised")
	}
	if routine.CurrentRevision != expectedRevision {
		return routine, revision, ErrStale
	}
	nextRevision := expectedRevision + 1
	if err = insertRoutineRevision(ctx, tx, routineID, nextRevision, spec, now); err != nil {
		return routine, revision, err
	}
	candidateRevision := RoutineRevision{RoutineID: routineID, Revision: nextRevision, ScheduleKind: spec.ScheduleKind, Schedule: spec.Schedule, EventTrigger: spec.EventTrigger, Steps: spec.Steps, PermittedConnections: spec.PermittedConnections}
	if err = validateRoutineBindingsTx(ctx, tx, candidateRevision, now); err != nil {
		return routine, revision, err
	}
	if err = validateEventTriggerTx(ctx, tx, candidateRevision, now); err != nil {
		return routine, revision, err
	}
	oldRevision, err := scanOptionalRoutineRevision(ctx, tx, routineID, expectedRevision)
	if err != nil {
		return routine, revision, err
	}
	if oldRevision.ScheduleKind == RoutineScheduleEvent || spec.ScheduleKind == RoutineScheduleEvent {
		targetSame := oldRevision.ScheduleKind == spec.ScheduleKind && oldRevision.EventTrigger != nil && spec.EventTrigger != nil && oldRevision.EventTrigger.sameTarget(*spec.EventTrigger)
		if !targetSame {
			if err = resetEventCursorTx(ctx, tx, routineID, now); err != nil {
				return routine, revision, err
			}
		}
	}
	state := routine.State
	nextFire := routine.NextFireAt
	pausedAt := routine.PausedAt
	if state == RoutineEnabled {
		state = RoutinePaused
		nextFire = 0
		pausedAt = now
	}
	result, err := tx.ExecContext(ctx, `UPDATE routines SET name=?,state=?,current_revision=?,next_fire_at=?,paused_at=?,updated_at=? WHERE routine_id=? AND current_revision=? AND state!='deleted'`, spec.Name, state, nextRevision, nextFire, pausedAt, now, routineID, expectedRevision)
	if err != nil {
		return routine, revision, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return routine, revision, err
	}
	if affected != 1 {
		return routine, revision, ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='skipped',delivery_state='failed',updated_at=? WHERE routine_id=? AND state='pending' AND revision!=?`, now, routineID, nextRevision); err != nil {
		return routine, revision, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_deliveries SET state='failed',last_error='routine revised before admission',updated_at=? WHERE routine_id=? AND state='pending'`, now, routineID); err != nil {
		return routine, revision, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO routine_requests(space_id,request_id,routine_id,revision) VALUES(?,?,?,?)`, spaceID, requestID, routineID, nextRevision); err != nil {
		return routine, revision, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return routine, revision, err
	}
	if err = tx.Commit(); err != nil {
		return routine, revision, err
	}
	routine.Name = spec.Name
	routine.State = state
	routine.CurrentRevision = nextRevision
	routine.NextFireAt = nextFire
	routine.PausedAt = pausedAt
	routine.UpdatedAt = now
	revision = RoutineRevision{RoutineID: routineID, Revision: nextRevision, ScheduleKind: spec.ScheduleKind, Schedule: spec.Schedule, EventTrigger: spec.EventTrigger, OriginatingAuthority: spec.OriginatingAuthority, CreatedBy: spec.CreatedBy, SourceProject: spec.SourceProject, Cwd: spec.Cwd, Prompt: spec.Prompt, Steps: append([]RoutineStepSpec{}, spec.Steps...), PermittedConnections: append([]RoutineConnectionBinding{}, spec.PermittedConnections...), SpendPolicy: spec.SpendPolicy, CreatedAt: now}
	return routine, revision, nil
}

func (s *Store) InspectRoutine(ctx context.Context, space, routineID string) (Routine, RoutineRevision, error) {
	var routine Routine
	var revision RoutineRevision
	if !validSpace(space) || routineID == "" {
		return routine, revision, errors.New("routine inspection requires a space and routine ID")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return routine, revision, err
	}
	defer tx.Rollback()
	routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=? AND spaces.name=?`, routineID, space))
	if errors.Is(err, sql.ErrNoRows) {
		return routine, revision, errors.New("routine not found")
	}
	if err != nil {
		return routine, revision, err
	}
	revision, err = scanOptionalRoutineRevision(ctx, tx, routineID, routine.CurrentRevision)
	if err != nil {
		return routine, revision, err
	}
	return routine, revision, tx.Commit()
}

// InspectRoutineByID reads a routine and its current revision without a space
// qualifier for host-internal scheduler paths that already operate on exact
// durable routine identity.
func (s *Store) InspectRoutineByID(ctx context.Context, routineID string) (Routine, RoutineRevision, error) {
	var routine Routine
	var revision RoutineRevision
	if routineID == "" {
		return routine, revision, errors.New("routine inspection requires a routine ID")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return routine, revision, err
	}
	defer tx.Rollback()
	routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=?`, routineID))
	if errors.Is(err, sql.ErrNoRows) {
		return routine, revision, errors.New("routine not found")
	}
	if err != nil {
		return routine, revision, err
	}
	revision, err = scanOptionalRoutineRevision(ctx, tx, routineID, routine.CurrentRevision)
	if err != nil {
		return routine, revision, err
	}
	return routine, revision, tx.Commit()
}

func (s *Store) ListRoutines(ctx context.Context, space string, includeDeleted bool) ([]Routine, error) {
	routines := make([]Routine, 0)
	if !validSpace(space) {
		return routines, errors.New("space is required")
	}
	query := `SELECT ` + routineColumns + ` FROM ` + routineFrom + ` WHERE spaces.name=?`
	args := []any{space}
	if !includeDeleted {
		query += ` AND routines.state!='deleted'`
	}
	query += ` ORDER BY routines.created_at,routines.routine_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return routines, err
	}
	defer rows.Close()
	for rows.Next() {
		routine, scanErr := scanRoutine(rows)
		if scanErr != nil {
			return routines, scanErr
		}
		routines = append(routines, routine)
	}
	return routines, rows.Err()
}

func validateRoutineBindingsTx(ctx context.Context, tx *sql.Tx, revision RoutineRevision, now int64) error {
	for _, binding := range revision.PermittedConnections {
		connection, err := scanConnection(tx.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE connection_id=?`, binding.ConnectionID))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: connection %s is missing", ErrRoutineBindingInvalid, binding.ConnectionID)
		}
		if err != nil {
			return err
		}
		if connection.AccountEpoch != binding.AccountEpoch {
			return fmt.Errorf("%w: connection %s account epoch changed", ErrRoutineBindingInvalid, binding.ConnectionID)
		}
		if connection.Status != ConnectionActive {
			return fmt.Errorf("%w: %w: connection %s is %s", ErrRoutineBindingInvalid, ErrRoutineBindingAuthUnavailable, binding.ConnectionID, connection.Status)
		}
		if !slices.Contains(connection.SupportedActions, binding.ActionID) {
			return fmt.Errorf("%w: action %s is outside the connection catalog", ErrRoutineBindingInvalid, binding.ActionID)
		}
		if err = ValidateTargetScope(connection.Provider, binding.TargetScope); err != nil {
			return fmt.Errorf("%w: target scope is invalid for %s", ErrRoutineBindingInvalid, connection.Provider)
		}
		grant, err := scanGrant(tx.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM connection_grants WHERE grant_id=?`, binding.GrantID))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: grant %s is missing", ErrRoutineBindingInvalid, binding.GrantID)
		}
		if err != nil {
			return err
		}
		if grant.ConnectionID != binding.ConnectionID || grant.AccountEpoch != binding.AccountEpoch || grant.ActionID != binding.ActionID {
			return fmt.Errorf("%w: grant %s identity does not match the routine binding", ErrRoutineBindingInvalid, binding.GrantID)
		}
		if grant.GrantKind != "standing" {
			return fmt.Errorf("%w: grant %s is not a standing routine grant", ErrRoutineBindingInvalid, binding.GrantID)
		}
		if grant.RevokedAt != 0 || (grant.ExpiresAt != 0 && grant.ExpiresAt <= now) {
			return fmt.Errorf("%w: grant %s is revoked or expired", ErrRoutineBindingInvalid, binding.GrantID)
		}
		if !TargetScopeCovers(connection.Provider, grant.TargetScope, binding.TargetScope) {
			return fmt.Errorf("%w: grant %s does not cover the exact routine target", ErrRoutineBindingInvalid, binding.GrantID)
		}
	}
	return nil
}

func routineSpaceID(ctx context.Context, tx *sql.Tx, routineID string) (int64, error) {
	var spaceID int64
	err := tx.QueryRowContext(ctx, `SELECT space_id FROM routines WHERE routine_id=?`, routineID).Scan(&spaceID)
	return spaceID, err
}

func (s *Store) EnableRoutine(ctx context.Context, space, routineID string, expectedRevision, nextFireAt, now int64) (Routine, error) {
	return s.enableRoutine(ctx, space, routineID, expectedRevision, nextFireAt, now, false)
}

func (s *Store) ResumeRoutine(ctx context.Context, space, routineID string, expectedRevision, nextFireAt, now int64) (Routine, error) {
	return s.enableRoutine(ctx, space, routineID, expectedRevision, nextFireAt, now, true)
}

func (s *Store) enableRoutine(ctx context.Context, space, routineID string, expectedRevision, nextFireAt, now int64, resume bool) (Routine, error) {
	var routine Routine
	if !validSpace(space) || routineID == "" || expectedRevision <= 0 || nextFireAt < 0 || now <= 0 {
		return routine, errors.New("routine enablement requires exact identity, a valid next fire, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routine, err
	}
	defer tx.Rollback()
	routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=? AND spaces.name=?`, routineID, space))
	if errors.Is(err, sql.ErrNoRows) {
		return routine, errors.New("routine not found")
	}
	if err != nil {
		return routine, err
	}
	if routine.CurrentRevision != expectedRevision {
		return routine, ErrStale
	}
	if routine.State == RoutineDeleted {
		return routine, errors.New("deleted routines cannot be enabled")
	}
	if resume && routine.State != RoutinePaused {
		return routine, errors.New("only a paused routine can be resumed")
	}
	if !resume && routine.State != RoutineDraft && routine.State != RoutinePaused {
		if routine.State == RoutineEnabled && routine.NextFireAt == nextFireAt {
			return routine, tx.Commit()
		}
		return routine, errors.New("only a draft or paused routine can be enabled")
	}
	revision, err := scanOptionalRoutineRevision(ctx, tx, routineID, expectedRevision)
	if err != nil {
		return routine, err
	}
	if err = validateRoutineBindingsTx(ctx, tx, revision, now); err != nil {
		return routine, err
	}
	if err = validateEventTriggerTx(ctx, tx, revision, now); err != nil {
		return routine, err
	}
	isEvent := revision.ScheduleKind == RoutineScheduleEvent
	if isEvent {
		if nextFireAt != 0 {
			return routine, errors.New("event routines never carry a computed next fire time")
		}
	} else if nextFireAt <= 0 || (resume && nextFireAt <= now) {
		return routine, errors.New("timed routines require a positive future next fire time")
	}
	wasPaused := routine.State == RoutinePaused
	priorState := RoutineDraft
	if resume {
		priorState = RoutinePaused
	}
	result, err := tx.ExecContext(ctx, `UPDATE routines SET state='enabled',next_fire_at=?,paused_at=0,updated_at=? WHERE routine_id=? AND current_revision=? AND state=?`, nextFireAt, now, routineID, expectedRevision, priorState)
	if err != nil {
		return routine, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return routine, err
	}
	if affected != 1 && !resume {
		result, err = tx.ExecContext(ctx, `UPDATE routines SET state='enabled',next_fire_at=?,paused_at=0,updated_at=? WHERE routine_id=? AND current_revision=? AND state='paused'`, nextFireAt, now, routineID, expectedRevision)
		if err != nil {
			return routine, err
		}
		affected, err = result.RowsAffected()
		if err != nil {
			return routine, err
		}
	}
	if affected != 1 {
		return routine, ErrStale
	}
	if isEvent && wasPaused {
		if err = resetEventCursorTx(ctx, tx, routineID, now); err != nil {
			return routine, err
		}
	}
	spaceID, err := routineSpaceID(ctx, tx, routineID)
	if err != nil {
		return routine, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return routine, err
	}
	if err = tx.Commit(); err != nil {
		return routine, err
	}
	routine.State = RoutineEnabled
	routine.NextFireAt = nextFireAt
	routine.PausedAt = 0
	routine.UpdatedAt = now
	return routine, nil
}

func (s *Store) PauseRoutine(ctx context.Context, space, routineID string, expectedRevision, now int64) (Routine, error) {
	var routine Routine
	if !validSpace(space) || routineID == "" || expectedRevision <= 0 || now <= 0 {
		return routine, errors.New("routine pause requires exact identity and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routine, err
	}
	defer tx.Rollback()
	routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=? AND spaces.name=?`, routineID, space))
	if errors.Is(err, sql.ErrNoRows) {
		return routine, errors.New("routine not found")
	}
	if err != nil {
		return routine, err
	}
	if routine.CurrentRevision != expectedRevision {
		return routine, ErrStale
	}
	if routine.State == RoutinePaused {
		return routine, tx.Commit()
	}
	if routine.State != RoutineEnabled {
		return routine, errors.New("only an enabled routine can be paused")
	}
	result, err := tx.ExecContext(ctx, `UPDATE routines SET state='paused',next_fire_at=0,paused_at=?,updated_at=? WHERE routine_id=? AND current_revision=? AND state='enabled'`, now, now, routineID, expectedRevision)
	if err != nil {
		return routine, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return routine, err
	}
	if affected != 1 {
		return routine, ErrStale
	}
	spaceID, err := routineSpaceID(ctx, tx, routineID)
	if err != nil {
		return routine, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return routine, err
	}
	if err = tx.Commit(); err != nil {
		return routine, err
	}
	routine.State = RoutinePaused
	routine.NextFireAt = 0
	routine.PausedAt = now
	routine.UpdatedAt = now
	return routine, nil
}

func (s *Store) PauseAllRoutines(ctx context.Context, space string, now int64) ([]Routine, error) {
	routines := make([]Routine, 0)
	if now <= 0 {
		return routines, errors.New("current time is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routines, err
	}
	defer tx.Rollback()
	query := `SELECT ` + routineColumns + ` FROM ` + routineFrom + ` WHERE routines.state='enabled'`
	args := []any{}
	if space != "" {
		if !validSpace(space) {
			return routines, errors.New("space is invalid")
		}
		query += ` AND spaces.name=?`
		args = append(args, space)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return routines, err
	}
	for rows.Next() {
		routine, scanErr := scanRoutine(rows)
		if scanErr != nil {
			rows.Close()
			return routines, scanErr
		}
		routines = append(routines, routine)
	}
	if err = rows.Close(); err != nil {
		return routines, err
	}
	if err = rows.Err(); err != nil {
		return routines, err
	}
	for index := range routines {
		result, execErr := tx.ExecContext(ctx, `UPDATE routines SET state='paused',next_fire_at=0,paused_at=?,updated_at=? WHERE routine_id=? AND state='enabled'`, now, now, routines[index].RoutineID)
		if execErr != nil {
			return routines, execErr
		}
		affected, execErr := result.RowsAffected()
		if execErr != nil {
			return routines, execErr
		}
		if affected == 1 {
			routines[index].State = RoutinePaused
			routines[index].NextFireAt = 0
			routines[index].PausedAt = now
			routines[index].UpdatedAt = now
			spaceID, spaceErr := routineSpaceID(ctx, tx, routines[index].RoutineID)
			if spaceErr != nil {
				return routines, spaceErr
			}
			if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
				return routines, err
			}
		}
	}
	return routines, tx.Commit()
}

func (s *Store) DeleteRoutine(ctx context.Context, space, routineID string, expectedRevision, now int64) (Routine, error) {
	var routine Routine
	if !validSpace(space) || routineID == "" || expectedRevision <= 0 || now <= 0 {
		return routine, errors.New("routine delete requires exact identity and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return routine, err
	}
	defer tx.Rollback()
	routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=? AND spaces.name=?`, routineID, space))
	if errors.Is(err, sql.ErrNoRows) {
		return routine, errors.New("routine not found")
	}
	if err != nil {
		return routine, err
	}
	if routine.CurrentRevision != expectedRevision {
		return routine, ErrStale
	}
	if routine.State == RoutineDeleted {
		return routine, tx.Commit()
	}
	result, err := tx.ExecContext(ctx, `UPDATE routines SET state='deleted',next_fire_at=0,deleted_at=?,updated_at=? WHERE routine_id=? AND current_revision=? AND state!='deleted'`, now, now, routineID, expectedRevision)
	if err != nil {
		return routine, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return routine, err
	}
	if affected != 1 {
		return routine, ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_occurrences SET state='cancelled',delivery_state='failed',updated_at=? WHERE routine_id=? AND state='pending'`, now, routineID); err != nil {
		return routine, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE routine_deliveries SET state='failed',last_error='routine deleted before admission',updated_at=? WHERE routine_id=? AND state='pending'`, now, routineID); err != nil {
		return routine, err
	}
	spaceID, err := routineSpaceID(ctx, tx, routineID)
	if err != nil {
		return routine, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "routine"); err != nil {
		return routine, err
	}
	if err = tx.Commit(); err != nil {
		return routine, err
	}
	routine.State = RoutineDeleted
	routine.NextFireAt = 0
	routine.DeletedAt = now
	routine.UpdatedAt = now
	return routine, nil
}

func (s *Store) ValidateRoutineBindings(ctx context.Context, revision RoutineRevision, now int64) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = validateRoutineBindingsTx(ctx, tx, revision, now); err != nil {
		return err
	}
	return tx.Commit()
}
