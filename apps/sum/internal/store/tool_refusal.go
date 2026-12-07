package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

func (s *Store) RefuseTool(ctx context.Context, space string, attemptID int64, callID, name string, input json.RawMessage) (ToolReceipt, error) {
	return s.refuseTool(ctx, space, attemptID, callID, name, input, false)
}

func (s *Store) RefuseCanceledTool(ctx context.Context, space string, attemptID int64, callID, name string, input json.RawMessage) (ToolReceipt, error) {
	return s.refuseTool(ctx, space, attemptID, callID, name, input, true)
}

func (s *Store) refuseTool(ctx context.Context, space string, attemptID int64, callID, name string, input json.RawMessage, canceled bool) (ToolReceipt, error) {
	var receipt ToolReceipt
	if !validSpace(space) || attemptID <= 0 || callID == "" || len(callID) > 256 || name == "" || len(name) > 128 || len(input) > 1024*1024 || !json.Valid(input) {
		return receipt, errors.New("invalid tool request")
	}
	payload, err := json.Marshal(struct {
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}{name, input})
	if err != nil {
		return receipt, err
	}
	sum := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(sum[:])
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
	var recordedFingerprint, storedName string
	err = tx.QueryRowContext(ctx, `SELECT id,name,fingerprint,outcome,revision FROM tool_receipts WHERE attempt_id=? AND call_id=?`, attemptID, callID).Scan(&receipt.ID, &storedName, &recordedFingerprint, &receipt.Outcome, &receipt.Revision)
	if err == nil {
		if storedName != "refused:"+name || recordedFingerprint != fingerprint {
			return ToolReceipt{}, ErrConflict
		}
		receipt.AttemptID = attemptID
		receipt.CallID = callID
		receipt.Name = name
		return receipt, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return receipt, err
	}
	if (!canceled && state != "dispatching") || (canceled && state != "cancel_requested") {
		return receipt, ErrStale
	}
	outcome := `{"error":"tool is not allowed"}`
	if canceled {
		outcome = `{"error":"tool call canceled"}`
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO tool_receipts(attempt_id,call_id,name,fingerprint,outcome) VALUES(?,?,?,?,?)`, attemptID, callID, "refused:"+name, fingerprint, outcome)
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
	return ToolReceipt{ID: id, AttemptID: attemptID, CallID: callID, Name: name, Outcome: outcome, Revision: 1}, nil
}
