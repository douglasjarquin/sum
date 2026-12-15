package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

func toolCallFingerprint(name string, input json.RawMessage) (string, error) {
	payload, err := json.Marshal(struct {
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}{name, input})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}

func validToolCall(space string, attemptID int64, callID, name string, input json.RawMessage) bool {
	return validSpace(space) && attemptID > 0 && callID != "" && len(callID) <= 256 && name != "" && len(name) <= 128 && len(input) <= 1024*1024 && json.Valid(input)
}

func toolAttemptState(ctx context.Context, tx *sql.Tx, space string, attemptID int64) (int64, string, error) {
	var spaceID int64
	var state string
	err := tx.QueryRowContext(ctx, `SELECT spaces.id,attempts.state FROM spaces JOIN messages ON messages.space_id=spaces.id JOIN attempts ON attempts.message_id=messages.id WHERE spaces.name=? AND attempts.id=?`, space, attemptID).Scan(&spaceID, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrStale
	}
	return spaceID, state, err
}

func scanExistingToolCall(ctx context.Context, tx *sql.Tx, attemptID int64, callID, name, fingerprint string) (ToolReceipt, bool, error) {
	var receipt ToolReceipt
	var storedName, storedFingerprint string
	err := tx.QueryRowContext(ctx, `SELECT id,name,fingerprint,outcome,revision FROM tool_receipts WHERE attempt_id=? AND call_id=?`, attemptID, callID).Scan(&receipt.ID, &storedName, &storedFingerprint, &receipt.Outcome, &receipt.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, false, nil
	}
	if err != nil {
		return receipt, false, err
	}
	if storedName != name || storedFingerprint != fingerprint {
		return receipt, false, ErrConflict
	}
	receipt.AttemptID = attemptID
	receipt.CallID = callID
	receipt.Name = name
	return receipt, true, nil
}

func (s *Store) PrepareToolCall(ctx context.Context, space string, attemptID int64, callID, name string, input json.RawMessage) (ToolReceipt, bool, error) {
	var receipt ToolReceipt
	if !validToolCall(space, attemptID, callID, name, input) {
		return receipt, false, errors.New("invalid tool call")
	}
	fingerprint, err := toolCallFingerprint(name, input)
	if err != nil {
		return receipt, false, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return receipt, false, err
	}
	defer tx.Rollback()
	_, state, err := toolAttemptState(ctx, tx, space, attemptID)
	if err != nil {
		return receipt, false, err
	}
	receipt, found, err := scanExistingToolCall(ctx, tx, attemptID, callID, name, fingerprint)
	if err != nil {
		return receipt, false, err
	}
	if found {
		return receipt, true, tx.Commit()
	}
	if state != "dispatching" {
		return receipt, false, ErrStale
	}
	return receipt, false, tx.Commit()
}

func (s *Store) CommitToolCall(ctx context.Context, space string, attemptID int64, callID, name string, input json.RawMessage, outcome string) (ToolReceipt, error) {
	var receipt ToolReceipt
	if !validToolCall(space, attemptID, callID, name, input) || outcome == "" || len(outcome) > 256*1024 || !json.Valid([]byte(outcome)) {
		return receipt, errors.New("invalid tool outcome")
	}
	fingerprint, err := toolCallFingerprint(name, input)
	if err != nil {
		return receipt, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback()
	spaceID, state, err := toolAttemptState(ctx, tx, space, attemptID)
	if err != nil {
		return receipt, err
	}
	receipt, found, err := scanExistingToolCall(ctx, tx, attemptID, callID, name, fingerprint)
	if err != nil {
		return receipt, err
	}
	if found {
		if receipt.Outcome != outcome {
			return ToolReceipt{}, ErrConflict
		}
		return receipt, tx.Commit()
	}
	if state != "dispatching" {
		return receipt, ErrStale
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO tool_receipts(attempt_id,call_id,name,fingerprint,outcome) VALUES(?,?,?,?,?)`, attemptID, callID, name, fingerprint, outcome)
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
