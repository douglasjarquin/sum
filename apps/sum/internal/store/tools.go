package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
)

type ToolReceipt struct {
	ID        int64  `json:"id"`
	AttemptID int64  `json:"attempt_id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Outcome   string `json:"outcome"`
	Revision  int64  `json:"revision"`
}

type memoryLookupMatch struct {
	Scope       string `json:"scope"`
	ProjectRoot string `json:"project_root,omitempty"`
	Revision    int64  `json:"revision"`
	ContentHash string `json:"content_hash,omitempty"`
}

type memoryLookupOutcome struct {
	Found   bool                `json:"found"`
	Memory  *Memory             `json:"memory,omitempty"`
	Error   string              `json:"error,omitempty"`
	Matches []memoryLookupMatch `json:"matches,omitempty"`
}

func normalizeMemoryLookupTarget(scope, projectRoot string) (string, string, error) {
	if scope == "" && projectRoot != "" {
		scope = "project"
	}
	if scope == "" {
		return "", "", nil
	}
	if !validMemoryScope(scope) {
		return "", "", errors.New("memory lookup scope must be space or project")
	}
	if scope == "space" {
		if projectRoot != "" {
			return "", "", errors.New("space memory lookup cannot carry a project root")
		}
		return scope, "", nil
	}
	if projectRoot == "" || !filepath.IsAbs(projectRoot) {
		return "", "", errors.New("project memory lookup requires an absolute project root")
	}
	return scope, filepath.Clean(projectRoot), nil
}

func memoryLookupFingerprint(name, scope, projectRoot string) (string, error) {
	if scope == "" && projectRoot == "" {
		return name, nil
	}
	payload, err := json.Marshal(struct {
		Name, Scope, ProjectRoot string
	}{name, scope, projectRoot})
	return string(payload), err
}

func scanServedMemory(row interface{ Scan(...any) error }) (Memory, error) {
	var memory Memory
	err := row.Scan(&memory.Name, &memory.Content, &memory.Revision, &memory.Scope, &memory.ProjectRoot, &memory.Location, &memory.ContentHash)
	return memory, err
}

func selectServedMemory(rows []Memory, scope, projectRoot string) (*Memory, []Memory) {
	if scope != "" {
		matches := []Memory{}
		for _, row := range rows {
			if row.Scope == scope && row.ProjectRoot == projectRoot {
				matches = append(matches, row)
			}
		}
		if len(matches) == 1 {
			return &matches[0], nil
		}
		return nil, matches
	}
	spaceRows := []Memory{}
	projectRows := []Memory{}
	for _, row := range rows {
		if row.Scope == "space" {
			spaceRows = append(spaceRows, row)
		} else if row.Scope == "project" {
			projectRows = append(projectRows, row)
		}
	}
	if len(spaceRows) == 1 {
		return &spaceRows[0], nil
	}
	if len(spaceRows) > 1 {
		return nil, spaceRows
	}
	if len(projectRows) == 1 {
		return &projectRows[0], nil
	}
	return nil, projectRows
}

// LookupMemoryTool commits the observed version before returning it to a caller.
func (s *Store) LookupMemoryTool(ctx context.Context, space string, attemptID int64, callID, name, scope, projectRoot string) (ToolReceipt, error) {
	var receipt ToolReceipt
	scope, projectRoot, targetErr := normalizeMemoryLookupTarget(scope, projectRoot)
	if !validSpace(space) || attemptID <= 0 || callID == "" || len(callID) > 256 || name == "" || len(name) > 128 || len(projectRoot) > 4096 || targetErr != nil {
		return receipt, errors.New("invalid Memory lookup")
	}
	fingerprint, err := memoryLookupFingerprint(name, scope, projectRoot)
	if err != nil {
		return receipt, err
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
	var existingFingerprint string
	err = tx.QueryRowContext(ctx, `SELECT id,name,fingerprint,outcome,revision FROM tool_receipts WHERE attempt_id=? AND call_id=?`, attemptID, callID).Scan(&receipt.ID, &receipt.Name, &existingFingerprint, &receipt.Outcome, &receipt.Revision)
	if err == nil {
		if receipt.Name != "lookup-memory" || existingFingerprint != fingerprint {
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
	memoryRows, err := tx.QueryContext(ctx, `SELECT name,content,revision,scope,project_root,location,content_hash FROM attempt_served_sources WHERE space_id=? AND attempt_id=? AND task_id=0 AND work_intent_id=0 AND source_type='memory' AND name=? ORDER BY scope,project_root`, spaceID, attemptID, name)
	if err != nil {
		return receipt, err
	}
	served := []Memory{}
	for memoryRows.Next() {
		memory, scanErr := scanServedMemory(memoryRows)
		if scanErr != nil {
			memoryRows.Close()
			return receipt, scanErr
		}
		served = append(served, memory)
	}
	if err = memoryRows.Err(); err != nil {
		memoryRows.Close()
		return receipt, err
	}
	if err = memoryRows.Close(); err != nil {
		return receipt, err
	}
	selected, matches := selectServedMemory(served, scope, projectRoot)
	result := memoryLookupOutcome{}
	if selected != nil {
		result.Found = true
		result.Memory = selected
	} else if len(matches) > 1 {
		result.Error = "ambiguous memory lookup: specify scope and project_root"
		result.Matches = make([]memoryLookupMatch, 0, len(matches))
		for _, match := range matches {
			result.Matches = append(result.Matches, memoryLookupMatch{Scope: match.Scope, ProjectRoot: match.ProjectRoot, Revision: match.Revision, ContentHash: match.ContentHash})
		}
	}
	outcome, err := json.Marshal(result)
	if err != nil {
		return receipt, err
	}
	inserted, err := tx.ExecContext(ctx, `INSERT INTO tool_receipts(attempt_id,call_id,name,fingerprint,outcome) VALUES(?,?,'lookup-memory',?,?)`, attemptID, callID, fingerprint, string(outcome))
	if err != nil {
		return receipt, err
	}
	id, err := inserted.LastInsertId()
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
