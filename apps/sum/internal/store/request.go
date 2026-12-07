package store

import (
	"context"
	"database/sql"
)

func claimRequest(ctx context.Context, tx *sql.Tx, spaceID int64, requestID, kind, fingerprint string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO request_keys(space_id,request_id,kind,fingerprint) VALUES(?,?,?,?) ON CONFLICT(space_id,request_id) DO NOTHING`, spaceID, requestID, kind, fingerprint); err != nil {
		return err
	}
	var existingKind, existingFingerprint string
	if err := tx.QueryRowContext(ctx, `SELECT kind,fingerprint FROM request_keys WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existingKind, &existingFingerprint); err != nil {
		return err
	}
	if existingKind != kind || existingFingerprint != fingerprint {
		return ErrConflict
	}
	return nil
}
