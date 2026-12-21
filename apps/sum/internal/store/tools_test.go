package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestApprovedMemoryToolIsBoundedAndReceipted(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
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
	if _, err = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "preferences", "", ""); !errors.Is(err, ErrStale) {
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
			calls[i], callErrs[i] = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "preferences", "", "")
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
	again, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "preferences", "", "")
	if err != nil || again != first {
		t.Fatalf("retry changed outcome: %+v %v", again, err)
	}
	if _, err = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "other", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting call: %v", err)
	}
	if _, err = s.LookupMemoryTool(ctx, "other", sent.AttemptID, "tool-2", "preferences", "", ""); !errors.Is(err, ErrStale) {
		t.Fatalf("cross-space call: %v", err)
	}
	if _, err = s.CancelAttempt(ctx, "work", "cancel-1", sent.AttemptID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-2", "preferences", "", ""); !errors.Is(err, ErrStale) {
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
	recovered, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "tool-1", "preferences", "", "")
	if err != nil || recovered != first {
		t.Fatalf("receipt after restart: %+v %v", recovered, err)
	}
}

func decodeMemoryLookupOutcome(t *testing.T, receipt ToolReceipt) memoryLookupOutcome {
	t.Helper()
	var outcome memoryLookupOutcome
	if err := json.Unmarshal([]byte(receipt.Outcome), &outcome); err != nil {
		t.Fatalf("decode memory lookup outcome %q: %v", receipt.Outcome, err)
	}
	return outcome
}

func TestApprovedLookupMemoryUsesImmutableServedSnapshot(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.EditMemory(ctx, "work", "memory-1", "notes", "one", "space", "", 0, "tester", "test", 1000); err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, "work", "send-1", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-1"); err != nil {
		t.Fatal(err)
	}
	served, err := s.ServedSources(ctx, "work", sent.AttemptID, 0, 0)
	if err != nil || len(served) != 1 || served[0].Content != "one" || served[0].Revision != 1 {
		t.Fatalf("served memory snapshot: %+v %v", served, err)
	}
	if _, err = s.EditMemory(ctx, "work", "memory-2", "notes", "two", "space", "", 1, "tester", "test", 1001); err != nil {
		t.Fatal(err)
	}
	running, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "lookup-1", "notes", "", "")
	if err != nil {
		t.Fatal(err)
	}
	runningOutcome := decodeMemoryLookupOutcome(t, running)
	if !runningOutcome.Found || runningOutcome.Memory == nil || runningOutcome.Memory.Content != "one" || runningOutcome.Memory.Revision != 1 || runningOutcome.Memory.Scope != "space" || runningOutcome.Memory.ProjectRoot != "" {
		t.Fatalf("running attempt did not read its immutable snapshot: %+v", runningOutcome)
	}
	if strings.Contains(running.Outcome, `"content":"two"`) || strings.Contains(running.Outcome, `"revision":2`) {
		t.Fatalf("running attempt observed live memory: %s", running.Outcome)
	}
	sent2, err := s.Send(ctx, "work", "send-2", "second")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent2.AttemptID, "backend-2"); err != nil {
		t.Fatal(err)
	}
	next, err := s.LookupMemoryTool(ctx, "work", sent2.AttemptID, "lookup-1", "notes", "", "")
	if err != nil {
		t.Fatal(err)
	}
	nextOutcome := decodeMemoryLookupOutcome(t, next)
	if !nextOutcome.Found || nextOutcome.Memory == nil || nextOutcome.Memory.Content != "two" || nextOutcome.Memory.Revision != 2 {
		t.Fatalf("subsequent attempt did not receive the edited memory revision: %+v", nextOutcome)
	}
}

func TestApprovedLookupMemoryServesProjectSnapshotImmutable(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root := t.TempDir()
	if _, err = s.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.EditMemory(ctx, "work", "memory-project-1", "notes", "project one", "project", root, 0, "tester", "test", 1000); err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, "work", "send-project-1", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-project-1"); err != nil {
		t.Fatal(err)
	}
	served, err := s.ServedSources(ctx, "work", sent.AttemptID, 0, 0)
	if err != nil || len(served) != 1 || served[0].Scope != "project" || served[0].ProjectRoot != root || served[0].Content != "project one" || served[0].Revision != 1 {
		t.Fatalf("project memory was not recorded in the served snapshot: %+v %v", served, err)
	}
	byName, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "lookup-project-name", "notes", "", "")
	if err != nil {
		t.Fatal(err)
	}
	byNameOutcome := decodeMemoryLookupOutcome(t, byName)
	if !byNameOutcome.Found || byNameOutcome.Memory == nil || byNameOutcome.Memory.Scope != "project" || byNameOutcome.Memory.ProjectRoot != root || byNameOutcome.Memory.Content != "project one" || byNameOutcome.Memory.Revision != 1 {
		t.Fatalf("project memory was not reachable by name: %+v", byNameOutcome)
	}
	if _, err = s.EditMemory(ctx, "work", "memory-project-2", "notes", "project two", "project", root, 1, "tester", "test", 1001); err != nil {
		t.Fatal(err)
	}
	exact, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "lookup-project-exact", "notes", "project", root)
	if err != nil {
		t.Fatal(err)
	}
	exactOutcome := decodeMemoryLookupOutcome(t, exact)
	if !exactOutcome.Found || exactOutcome.Memory == nil || exactOutcome.Memory.Content != "project one" || exactOutcome.Memory.Revision != 1 || exactOutcome.Memory.ProjectRoot != root {
		t.Fatalf("running attempt did not keep the project snapshot: %+v", exactOutcome)
	}
	sent2, err := s.Send(ctx, "work", "send-project-2", "second")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent2.AttemptID, "backend-project-2"); err != nil {
		t.Fatal(err)
	}
	next, err := s.LookupMemoryTool(ctx, "work", sent2.AttemptID, "lookup-project-exact", "notes", "", root)
	if err != nil {
		t.Fatal(err)
	}
	nextOutcome := decodeMemoryLookupOutcome(t, next)
	if !nextOutcome.Found || nextOutcome.Memory == nil || nextOutcome.Memory.Content != "project two" || nextOutcome.Memory.Revision != 2 || nextOutcome.Memory.ProjectRoot != root {
		t.Fatalf("subsequent attempt did not receive the edited project memory: %+v", nextOutcome)
	}
}

func TestApprovedThreadKnowledgeSnapshotIsDeliveredWithImmutableSkillContent(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("original skill\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveProject(ctx, "work", "project-skill", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveSkillSource(ctx, "work", "skill-snapshot", "review", root, "SKILL.md", 0); err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, "work", "send-skill-snapshot", "inspect")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-skill-snapshot"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("edited after dispatch\n"), 0600); err != nil {
		t.Fatal(err)
	}
	served, err := s.ServedSources(ctx, "work", sent.AttemptID, 0, 0)
	if err != nil || len(served) != 1 {
		t.Fatalf("thread served skill rows: %+v %v", served, err)
	}
	row := served[0]
	if row.SourceType != "skill" || row.Content != "original skill\n" || row.DeliveryState != ServedSourceDelivered || row.DeliveredAt == 0 || row.ContentHash == "" {
		t.Fatalf("thread dispatch did not preserve an immutable delivered skill snapshot: %+v", row)
	}
}

func TestApprovedLookupMemoryScopedSelectionIsDeterministic(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rootBase := t.TempDir()
	rootA := filepath.Join(rootBase, "a")
	rootB := filepath.Join(rootBase, "b")
	for _, root := range []string{rootA, rootB} {
		if err = os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, space := range []string{"work", "isolated"} {
		if _, err = s.SaveProject(ctx, space, "project-a-"+space, "a", rootA, 0); err != nil {
			t.Fatal(err)
		}
		if _, err = s.SaveProject(ctx, space, "project-b-"+space, "b", rootB, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.EditMemory(ctx, "work", "memory-space", "notes", "space value", "space", "", 0, "tester", "test", 1000); err != nil {
		t.Fatal(err)
	}
	if _, err = s.EditMemory(ctx, "work", "memory-project-a", "notes", "project a", "project", rootA, 0, "tester", "test", 1001); err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, "work", "send-work", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-work"); err != nil {
		t.Fatal(err)
	}
	legacy, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "lookup-legacy", "notes", "", "")
	if err != nil {
		t.Fatal(err)
	}
	legacyOutcome := decodeMemoryLookupOutcome(t, legacy)
	if !legacyOutcome.Found || legacyOutcome.Memory == nil || legacyOutcome.Memory.Scope != "space" || legacyOutcome.Memory.Content != "space value" {
		t.Fatalf("name-only lookup did not preserve the space-first legacy result: %+v", legacyOutcome)
	}
	if _, err = s.LookupMemoryTool(ctx, "work", sent.AttemptID, "lookup-legacy", "notes", "project", rootA); !errors.Is(err, ErrConflict) {
		t.Fatalf("same call ID with a different scoped lookup did not conflict: %v", err)
	}
	project, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "lookup-project", "notes", "project", rootA)
	if err != nil {
		t.Fatal(err)
	}
	projectOutcome := decodeMemoryLookupOutcome(t, project)
	if !projectOutcome.Found || projectOutcome.Memory == nil || projectOutcome.Memory.Scope != "project" || projectOutcome.Memory.ProjectRoot != rootA || projectOutcome.Memory.Content != "project a" {
		t.Fatalf("exact scoped lookup did not reach the project row: %+v", projectOutcome)
	}
	if _, err = s.EditMemory(ctx, "isolated", "memory-project-a", "notes", "project a", "project", rootA, 0, "tester", "test", 1002); err != nil {
		t.Fatal(err)
	}
	if _, err = s.EditMemory(ctx, "isolated", "memory-project-b", "notes", "project b", "project", rootB, 0, "tester", "test", 1003); err != nil {
		t.Fatal(err)
	}
	isolatedSend, err := s.Send(ctx, "isolated", "send-isolated", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, isolatedSend.AttemptID, "backend-isolated"); err != nil {
		t.Fatal(err)
	}
	ambiguous, err := s.LookupMemoryTool(ctx, "isolated", isolatedSend.AttemptID, "lookup-ambiguous", "notes", "", "")
	if err != nil {
		t.Fatal(err)
	}
	ambiguousOutcome := decodeMemoryLookupOutcome(t, ambiguous)
	if ambiguousOutcome.Found || !strings.Contains(ambiguousOutcome.Error, "ambiguous memory lookup") || len(ambiguousOutcome.Matches) != 2 || ambiguousOutcome.Matches[0].ProjectRoot != rootA || ambiguousOutcome.Matches[1].ProjectRoot != rootB {
		t.Fatalf("multiple project rows were not a deterministic ambiguity: %+v", ambiguousOutcome)
	}
	exact, err := s.LookupMemoryTool(ctx, "isolated", isolatedSend.AttemptID, "lookup-exact", "notes", "project", rootB)
	if err != nil {
		t.Fatal(err)
	}
	exactOutcome := decodeMemoryLookupOutcome(t, exact)
	if !exactOutcome.Found || exactOutcome.Memory == nil || exactOutcome.Memory.ProjectRoot != rootB || exactOutcome.Memory.Content != "project b" {
		t.Fatalf("exact scoped lookup did not resolve an ambiguous project row: %+v", exactOutcome)
	}
}

func TestApprovedLookupMemoryDoesNotFallBackToLiveMemory(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sent, err := s.Send(ctx, "work", "send-before-memory", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "backend-before-memory"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.EditMemory(ctx, "work", "memory-after-dispatch", "notes", "live", "space", "", 0, "tester", "test", 1000); err != nil {
		t.Fatal(err)
	}
	receipt, err := s.LookupMemoryTool(ctx, "work", sent.AttemptID, "lookup-after-dispatch", "notes", "", "")
	if err != nil {
		t.Fatal(err)
	}
	outcome := decodeMemoryLookupOutcome(t, receipt)
	if outcome.Found || outcome.Memory != nil {
		t.Fatalf("lookup fell back to live memory outside the attempt snapshot: %+v", outcome)
	}
}
