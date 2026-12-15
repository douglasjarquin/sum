package store

import (
	"context"
	"database/sql"
	"errors"
)

type RoutineView struct {
	Routine     Routine             `json:"routine"`
	Revision    RoutineRevision     `json:"revision"`
	Occurrences []RoutineOccurrence `json:"occurrences"`
	Deliveries  []RoutineDelivery   `json:"deliveries"`
	Runs        []RoutineRun        `json:"runs"`
}

func scanRoutineOccurrencesTx(ctx context.Context, tx *sql.Tx, routineID string, limit int64) ([]RoutineOccurrence, error) {
	occurrences := make([]RoutineOccurrence, 0)
	rows, err := tx.QueryContext(ctx, `SELECT `+routineOccurrenceColumns+` FROM routine_occurrences WHERE routine_id=? ORDER BY planned_at DESC,created_at DESC LIMIT ?`, routineID, limit)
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

func scanRoutineDeliveriesTx(ctx context.Context, tx *sql.Tx, routineID string, limit int64) ([]RoutineDelivery, error) {
	deliveries := make([]RoutineDelivery, 0)
	rows, err := tx.QueryContext(ctx, `SELECT `+routineDeliveryColumns+` FROM routine_deliveries JOIN spaces ON spaces.id=routine_deliveries.space_id WHERE routine_deliveries.routine_id=? ORDER BY routine_deliveries.created_at DESC,routine_deliveries.delivery_id DESC LIMIT ?`, routineID, limit)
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

func scanRoutineRunsTx(ctx context.Context, tx *sql.Tx, routineID string, limit int64) ([]RoutineRun, error) {
	runs := make([]RoutineRun, 0)
	rows, err := tx.QueryContext(ctx, `SELECT `+routineRunColumns+` FROM routine_runs WHERE routine_id=? ORDER BY run_id DESC LIMIT ?`, routineID, limit)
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

func routineViewsTx(ctx context.Context, tx *sql.Tx, space string, includeDeleted bool) ([]RoutineView, error) {
	views := make([]RoutineView, 0)
	if !validSpace(space) {
		return views, errors.New("space is required")
	}
	query := `SELECT ` + routineColumns + ` FROM ` + routineFrom + ` WHERE spaces.name=?`
	if !includeDeleted {
		query += ` AND routines.state!='deleted'`
	}
	query += ` ORDER BY routines.created_at,routines.routine_id`
	rows, err := tx.QueryContext(ctx, query, space)
	if err != nil {
		return views, err
	}
	routines := make([]Routine, 0)
	for rows.Next() {
		routine, scanErr := scanRoutine(rows)
		if scanErr != nil {
			rows.Close()
			return views, scanErr
		}
		routines = append(routines, routine)
	}
	if err = rows.Close(); err != nil {
		return views, err
	}
	if err = rows.Err(); err != nil {
		return views, err
	}
	for _, routine := range routines {
		view := RoutineView{Routine: routine, Occurrences: make([]RoutineOccurrence, 0), Deliveries: make([]RoutineDelivery, 0), Runs: make([]RoutineRun, 0)}
		view.Revision, err = scanOptionalRoutineRevision(ctx, tx, routine.RoutineID, routine.CurrentRevision)
		if err != nil {
			return views, err
		}
		view.Occurrences, err = scanRoutineOccurrencesTx(ctx, tx, routine.RoutineID, 20)
		if err != nil {
			return views, err
		}
		view.Deliveries, err = scanRoutineDeliveriesTx(ctx, tx, routine.RoutineID, 20)
		if err != nil {
			return views, err
		}
		view.Runs, err = scanRoutineRunsTx(ctx, tx, routine.RoutineID, 20)
		if err != nil {
			return views, err
		}
		views = append(views, view)
	}
	return views, nil
}

func (s *Store) ListRoutineViews(ctx context.Context, space string, includeDeleted bool) ([]RoutineView, error) {
	views := []RoutineView{}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return views, err
	}
	defer tx.Rollback()
	views, err = routineViewsTx(ctx, tx, space, includeDeleted)
	if err != nil {
		return views, err
	}
	return views, tx.Commit()
}

func (s *Store) InspectRoutineView(ctx context.Context, space, routineID string) (RoutineView, error) {
	view := RoutineView{Occurrences: make([]RoutineOccurrence, 0), Deliveries: make([]RoutineDelivery, 0), Runs: make([]RoutineRun, 0)}
	if !validSpace(space) || routineID == "" {
		return view, errors.New("routine view requires a space and routine ID")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return view, err
	}
	defer tx.Rollback()
	view.Routine, err = scanRoutine(tx.QueryRowContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE routines.routine_id=? AND spaces.name=?`, routineID, space))
	if errors.Is(err, sql.ErrNoRows) {
		return view, errors.New("routine not found")
	}
	if err != nil {
		return view, err
	}
	view.Revision, err = scanOptionalRoutineRevision(ctx, tx, routineID, view.Routine.CurrentRevision)
	if err != nil {
		return view, err
	}
	view.Occurrences, err = scanRoutineOccurrencesTx(ctx, tx, routineID, 100)
	if err != nil {
		return view, err
	}
	view.Deliveries, err = scanRoutineDeliveriesTx(ctx, tx, routineID, 100)
	if err != nil {
		return view, err
	}
	view.Runs, err = scanRoutineRunsTx(ctx, tx, routineID, 100)
	if err != nil {
		return view, err
	}
	return view, tx.Commit()
}
