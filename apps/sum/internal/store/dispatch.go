package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
)

func (s *Store) NextPending(ctx context.Context) (engine.Attempt, error) {
	var attempt engine.Attempt
	var threadID, messageID int64
	err := s.db.QueryRowContext(ctx, `WITH RECURSIVE ancestry(ancestor,descendant) AS (
  SELECT parent_attempt_id,child_attempt_id FROM continuations
  UNION ALL SELECT ancestry.ancestor,continuations.child_attempt_id FROM ancestry JOIN continuations ON continuations.parent_attempt_id=ancestry.descendant
 )
 SELECT attempts.id,spaces.name,threads.id,messages.id,messages.text FROM attempts JOIN messages ON messages.id=attempts.message_id JOIN spaces ON spaces.id=messages.space_id JOIN threads ON threads.space_id=spaces.id
 WHERE attempts.state='pending' AND (
  EXISTS (SELECT 1 FROM ancestry JOIN attempts ancestor_attempt ON ancestor_attempt.id=ancestry.ancestor WHERE ancestry.descendant=attempts.id AND ancestor_attempt.state='uncertain')
  OR NOT EXISTS (SELECT 1 FROM attempts uncertain JOIN messages prior ON prior.id=uncertain.message_id WHERE prior.space_id=messages.space_id AND uncertain.state='uncertain' AND NOT EXISTS (SELECT 1 FROM ancestry JOIN attempts resolved ON resolved.id=ancestry.descendant WHERE ancestry.ancestor=uncertain.id AND resolved.state='completed'))
 ) ORDER BY CASE WHEN EXISTS (SELECT 1 FROM ancestry WHERE ancestry.descendant=attempts.id) THEN 0 ELSE 1 END,attempts.id LIMIT 1`).Scan(&attempt.ID, &attempt.Space, &threadID, &messageID, &attempt.Message)
	if errors.Is(err, sql.ErrNoRows) {
		return attempt, nil
	}
	if err != nil {
		return attempt, err
	}
	attempt.ThreadID = strconv.FormatInt(threadID, 10)
	rows, err := s.db.QueryContext(ctx, `SELECT m.text,COALESCE((SELECT group_concat(text,'') FROM (SELECT text FROM assistant_chunks WHERE attempt_id=(SELECT id FROM attempts WHERE message_id=m.id AND state='completed' ORDER BY id DESC LIMIT 1) ORDER BY ordinal)),'') FROM messages m JOIN spaces ON spaces.id=m.space_id WHERE spaces.name=? AND m.id<? AND EXISTS(SELECT 1 FROM attempts WHERE attempts.message_id=m.id AND attempts.state='completed') ORDER BY m.id`, attempt.Space, messageID)
	if err != nil {
		return engine.Attempt{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var user, assistant string
		if err = rows.Scan(&user, &assistant); err != nil {
			return engine.Attempt{}, err
		}
		if assistant != "" {
			attempt.History = append(attempt.History, engine.Message{Role: "user", Text: user}, engine.Message{Role: "assistant", Text: assistant})
		}
	}
	if err = rows.Err(); err != nil {
		return engine.Attempt{}, err
	}
	return attempt, nil
}

func (s *Store) MarkUncertain(ctx context.Context, id int64, backendRef string) error {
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
	if (state != "dispatching" && state != "cancel_requested") || ref != backendRef {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE attempts SET state='uncertain' WHERE id=?`, id); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "attempt"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) FinishCanceled(ctx context.Context, id int64, backendRef string) error {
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
	if state != "cancel_requested" || ref != backendRef {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, `UPDATE attempts SET state='canceled',outcome='canceled' WHERE id=?`, id); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "attempt"); err != nil {
		return err
	}
	return tx.Commit()
}
