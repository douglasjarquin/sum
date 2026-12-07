package store

import (
	"context"
	"database/sql"
	"errors"
	"unicode/utf8"
)

func (s *Store) AppendAssistantChunk(ctx context.Context, attemptID int64, backendRef string, ordinal int64, text string) error {
	if attemptID <= 0 || backendRef == "" || ordinal <= 0 || text == "" || len(text) > 64*1024 || !utf8.ValidString(text) {
		return errors.New("invalid assistant chunk")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var spaceID int64
	var state, ref string
	err = tx.QueryRowContext(ctx, `SELECT messages.space_id,attempts.state,attempts.backend_ref FROM attempts JOIN messages ON messages.id=attempts.message_id WHERE attempts.id=?`, attemptID).Scan(&spaceID, &state, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	if ref != backendRef {
		return ErrStale
	}
	var prior string
	err = tx.QueryRowContext(ctx, `SELECT text FROM assistant_chunks WHERE attempt_id=? AND ordinal=?`, attemptID, ordinal).Scan(&prior)
	if err == nil {
		if prior != text {
			return ErrConflict
		}
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if state != "dispatching" && state != "cancel_requested" {
		return ErrStale
	}
	var last int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(ordinal),0) FROM assistant_chunks WHERE attempt_id=?`, attemptID).Scan(&last); err != nil {
		return err
	}
	if ordinal != last+1 {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO assistant_chunks(attempt_id,ordinal,text) VALUES(?,?,?)`, attemptID, ordinal, text); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "assistant-chunk"); err != nil {
		return err
	}
	return tx.Commit()
}
