package store

import (
	"context"
	"database/sql"
	"errors"
)

func (s *Store) RejectMemory(ctx context.Context, space string, id, decisionRevision, targetRevision int64, authorized bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !authorized {
		return ErrAuthority
	}
	var spaceID, revision, target int64
	var state string
	err = tx.QueryRowContext(ctx, `SELECT decisions.space_id,decisions.revision,decisions.target_revision,decisions.state FROM decisions JOIN spaces ON spaces.id=decisions.space_id WHERE decisions.id=? AND spaces.name=?`, id, space).Scan(&spaceID, &revision, &target, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	if state != "pending" || revision != decisionRevision || target != targetRevision {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE decisions SET state='rejected',revision=revision+1 WHERE id=?`, id); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "decision"); err != nil {
		return err
	}
	return tx.Commit()
}
