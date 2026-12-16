package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

type ToolReceipt struct {
	ID        int64  `json:"id"`
	AttemptID int64  `json:"attempt_id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Outcome   string `json:"outcome"`
	Revision  int64  `json:"revision"`
}

// LookupMemoryTool commits the observed version before returning it to a caller.
func (s *Store) LookupMemoryTool(ctx context.Context, space string, attemptID int64, callID, name string) (ToolReceipt, error) {
	var receipt ToolReceipt
	if !validSpace(space) || attemptID <= 0 || callID == "" || len(callID) > 256 || name == "" || len(name) > 128 {
		return receipt, errors.New("invalid Memory lookup")
	}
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
	var fingerprint string
	err = tx.QueryRowContext(ctx, `SELECT id,name,fingerprint,outcome,revision FROM tool_receipts WHERE attempt_id=? AND call_id=?`, attemptID, callID).Scan(&receipt.ID, &receipt.Name, &fingerprint, &receipt.Outcome, &receipt.Revision)
	if err == nil {
		if receipt.Name != "lookup-memory" || fingerprint != name {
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
	var memory Memory
	err = tx.QueryRowContext(ctx, `SELECT `+memoryColumns+` FROM memory WHERE space_id=? AND memory.name=? AND memory.scope='space' AND memory.project_root=''`, spaceID, name).Scan(&memory.Name, &memory.Content, &memory.Revision, &memory.Scope, &memory.ProjectRoot, &memory.Location, &memory.ContentHash, &memory.UpdatedBy, &memory.Origin, &memory.UpdatedAt, &memory.LastRequestID)
	var outcome []byte
	if errors.Is(err, sql.ErrNoRows) {
		outcome = []byte(`{"found":false}`)
	} else if err != nil {
		return receipt, err
	} else {
		outcome, err = json.Marshal(struct {
			Found  bool   `json:"found"`
			Memory Memory `json:"memory"`
		}{true, memory})
		if err != nil {
			return receipt, err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO tool_receipts(attempt_id,call_id,name,fingerprint,outcome) VALUES(?,?,'lookup-memory',?,?)`, attemptID, callID, name, string(outcome))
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
	return ToolReceipt{ID: id, AttemptID: attemptID, CallID: callID, Name: "lookup-memory", Outcome: string(outcome), Revision: 1}, nil
}
