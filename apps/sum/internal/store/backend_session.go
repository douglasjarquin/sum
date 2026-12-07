package store

import (
	"context"
	"database/sql"
	"errors"
)

func (s *Store) AttachBackendSession(ctx context.Context, id int64, dispatchRef, sessionID string) error {
	if sessionID == "" || len(sessionID) > 128 {
		return errors.New("invalid backend session")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var spaceID int64
	var state, ref string
	err = tx.QueryRowContext(ctx, `SELECT messages.space_id,attempts.state,attempts.backend_ref FROM attempts JOIN messages ON messages.id=attempts.message_id WHERE attempts.id=?`, id).Scan(&spaceID, &state, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	if (state != "dispatching" && state != "cancel_requested") || ref != dispatchRef {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE attempts SET backend_ref=? WHERE id=?`, sessionID, id); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "attempt"); err != nil {
		return err
	}
	return tx.Commit()
}
