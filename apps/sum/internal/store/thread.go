package store

import (
	"context"
	"database/sql"
)

func ensureSpace(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO spaces(name) VALUES(?) ON CONFLICT(name) DO NOTHING`, name); err != nil {
		return 0, err
	}
	var id int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE name=?`, name).Scan(&id); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO threads(space_id) VALUES(?) ON CONFLICT(space_id) DO NOTHING`, id); err != nil {
		return 0, err
	}
	return id, nil
}
