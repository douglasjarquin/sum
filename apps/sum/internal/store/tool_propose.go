package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

func (s *Store) ProposeMemoryTool(ctx context.Context, space string, attemptID int64, callID, name, content string, targetRevision int64) (ToolReceipt, error) {
	var receipt ToolReceipt
	if !validSpace(space) || attemptID <= 0 || callID == "" || len(callID) > 256 || name == "" || len(name) > 128 || len(content) > 64*1024 || targetRevision < 0 {
		return receipt, errors.New("invalid Memory proposal tool call")
	}
	payload, err := json.Marshal(struct {
		Name, Content string
		Revision      int64
	}{name, content, targetRevision})
	if err != nil {
		return receipt, err
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback()
	var spaceID int64
	var state string
	err = tx.QueryRowContext(ctx, `SELECT spaces.id,attempts.state FROM spaces JOIN messages ON messages.space_id=spaces.id JOIN attempts ON attempts.message_id=messages.id WHERE spaces.name=? AND attempts.id=?`, space, attemptID).Scan(&spaceID, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, ErrStale
	}
	if err != nil {
		return receipt, err
	}
	var recordedFingerprint string
	err = tx.QueryRowContext(ctx, `SELECT id,name,fingerprint,outcome,revision FROM tool_receipts WHERE attempt_id=? AND call_id=?`, attemptID, callID).Scan(&receipt.ID, &receipt.Name, &recordedFingerprint, &receipt.Outcome, &receipt.Revision)
	if err == nil {
		if receipt.Name != "propose-memory" || recordedFingerprint != fingerprint {
			return ToolReceipt{}, ErrConflict
		}
		receipt.AttemptID = attemptID
		receipt.CallID = callID
		return receipt, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return receipt, err
	}
	if state != "dispatching" {
		return receipt, ErrStale
	}
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM memory WHERE space_id=? AND name=?`, spaceID, name).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return receipt, err
	}
	outcome := `{"error":"stale Memory revision"}`
	if current == targetRevision {
		result, err := tx.ExecContext(ctx, `INSERT INTO decisions(space_id,name,content,target_revision,revision,state) VALUES(?,?,?,?,1,'pending')`, spaceID, name, content, targetRevision)
		if err != nil {
			return receipt, err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return receipt, err
		}
		body, err := json.Marshal(Decision{ID: id, Revision: 1, TargetRevision: targetRevision, Name: name, Content: content, State: "pending"})
		if err != nil {
			return receipt, err
		}
		outcome = string(body)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO tool_receipts(attempt_id,call_id,name,fingerprint,outcome) VALUES(?,?,'propose-memory',?,?)`, attemptID, callID, fingerprint, outcome)
	if err != nil {
		return receipt, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return receipt, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "tool-receipt"); err != nil {
		return receipt, err
	}
	if err = tx.Commit(); err != nil {
		return receipt, err
	}
	return ToolReceipt{ID: id, AttemptID: attemptID, CallID: callID, Name: "propose-memory", Outcome: outcome, Revision: 1}, nil
}
