package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestApprovedMemoryToolRequiresRevisionBoundDecision(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sent, err := s.Send(ctx, "work", "message-1", "Remember my summary preference")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-1"); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.ProposeMemoryTool(ctx, "work", sent.AttemptID, "call-1", "preferences", "Use concise summaries", 0)
	if err != nil {
		t.Fatal(err)
	}
	var decision Decision
	if err = json.Unmarshal([]byte(receipt.Outcome), &decision); err != nil || decision.ID == 0 {
		t.Fatalf("proposal receipt: %+v %v", receipt, err)
	}
	snap, err := s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Memory) != 0 || len(snap.Decisions) != 1 {
		t.Fatalf("proposal applied without approval: %+v", snap)
	}
	if err = s.AcceptMemory(ctx, "work", decision.ID, decision.Revision, decision.TargetRevision, false); !errors.Is(err, ErrAuthority) {
		t.Fatalf("unauthorized approval: %v", err)
	}
	if err = s.AcceptMemory(ctx, "work", decision.ID, decision.Revision, decision.TargetRevision, true); err != nil {
		t.Fatal(err)
	}
	if err = s.AcceptMemory(ctx, "work", decision.ID, decision.Revision, decision.TargetRevision, true); !errors.Is(err, ErrStale) {
		t.Fatalf("repeated approval: %v", err)
	}
	retry, err := s.ProposeMemoryTool(ctx, "work", sent.AttemptID, "call-1", "preferences", "Use concise summaries", 0)
	if err != nil || retry != receipt {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	if _, err = s.ProposeMemoryTool(ctx, "work", sent.AttemptID, "call-1", "preferences", "Use detailed summaries", 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed call: %v", err)
	}
	stale, err := s.ProposeMemoryTool(ctx, "work", sent.AttemptID, "call-2", "preferences", "Use detailed summaries", 0)
	if err != nil || stale.Outcome != `{"error":"stale Memory revision"}` {
		t.Fatalf("stale proposal: %+v %v", stale, err)
	}
	snap, err = s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Decisions) != 0 || len(snap.Memory) != 1 || snap.Memory[0].Content != "Use concise summaries" {
		t.Fatalf("final Memory: %+v", snap)
	}
}
