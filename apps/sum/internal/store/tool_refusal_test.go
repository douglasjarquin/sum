package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedToolBoundaryRecordsRefusalWithoutRunningCommand(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(root, "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sent, err := s.Send(ctx, "work", "message-1", "Inspect project status")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-1"); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "forbidden")
	input, err := json.Marshal(map[string]string{"command": "touch " + target})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.RefuseTool(ctx, "work", sent.AttemptID, "call-1", "exec_command", input)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == 0 || first.Outcome != `{"error":"tool is not allowed"}` {
		t.Fatalf("refusal: %+v", first)
	}
	if _, err = os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("forbidden command changed the filesystem: %v", err)
	}
	second, err := s.RefuseTool(ctx, "work", sent.AttemptID, "call-1", "exec_command", input)
	if err != nil || first != second {
		t.Fatalf("retry: %+v %v", second, err)
	}
	if _, err = s.RefuseTool(ctx, "work", sent.AttemptID, "call-1", "exec_command", json.RawMessage(`{"command":"pwd"}`)); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed call: %v", err)
	}
	alias, err := s.RefuseTool(ctx, "work", sent.AttemptID, "call-alias", "lookup-memory", json.RawMessage(`{"name":"preferences"}`))
	if err != nil || alias.Outcome != `{"error":"tool is not allowed"}` {
		t.Fatalf("undeclared alias: %+v %v", alias, err)
	}
	if _, err = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "call-1", "preferences", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed tool: %v", err)
	}
	if _, err = s.RefuseTool(ctx, "other", sent.AttemptID, "call-2", "exec_command", input); !errors.Is(err, ErrStale) {
		t.Fatalf("cross-space call: %v", err)
	}
}
