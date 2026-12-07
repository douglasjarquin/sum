package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestApprovedMemoryToolIsBoundedAndReceipted(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "thread.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	decision, err := s.ProposeMemory(ctx, "work", "proposal-1", "preferences", "Use concise summaries", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AcceptMemory(ctx, "work", decision.ID, decision.Revision, decision.TargetRevision, true); err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, "work", "message-1", "Summarize the build")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "preferences"); !errors.Is(err, ErrStale) {
		t.Fatalf("pending attempt used tool: %v", err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-1"); err != nil {
		t.Fatal(err)
	}
	var calls [2]ToolReceipt
	var callErrs [2]error
	var group sync.WaitGroup
	for i := range calls {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			calls[i], callErrs[i] = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "preferences")
		}(i)
	}
	group.Wait()
	if callErrs[0] != nil || callErrs[1] != nil || calls[0] != calls[1] {
		t.Fatalf("concurrent retry: %+v %+v", calls, callErrs)
	}
	first := calls[0]
	if !strings.Contains(first.Outcome, "Use concise summaries") || first.ID == 0 {
		t.Fatalf("receipt: %+v", first)
	}
	decision, err = s.ProposeMemory(ctx, "work", "proposal-2", "preferences", "Use detailed summaries", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AcceptMemory(ctx, "work", decision.ID, decision.Revision, decision.TargetRevision, true); err != nil {
		t.Fatal(err)
	}
	again, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "preferences")
	if err != nil || again != first {
		t.Fatalf("retry changed outcome: %+v %v", again, err)
	}
	if _, err = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "other"); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting call: %v", err)
	}
	if _, err = s.LookupMemoryTool(ctx, "other", sent.AttemptID, "tool-2", "preferences"); !errors.Is(err, ErrStale) {
		t.Fatalf("cross-space call: %v", err)
	}
	if _, err = s.CancelAttempt(ctx, "work", "cancel-1", sent.AttemptID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-2", "preferences"); !errors.Is(err, ErrStale) {
		t.Fatalf("cancelled call: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recovered, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "preferences")
	if err != nil || recovered != first {
		t.Fatalf("receipt after restart: %+v %v", recovered, err)
	}
}
