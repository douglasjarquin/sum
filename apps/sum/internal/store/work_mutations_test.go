package store

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestTaskMutationGuardRejectsStaleRevisionWithoutUndoingNewerPark(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Race the board", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.StartTaskGuarded(ctx, "work", task.ID, now+1, TaskMutationGuard{RequestID: "client-b-start", ExpectedRevision: task.Revision})
	if err != nil {
		t.Fatal(err)
	}
	parked, err := s.ParkTaskGuarded(ctx, "work", task.ID, now+2, TaskMutationGuard{RequestID: "client-b-park", ExpectedRevision: started.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if !parked.Parked || parked.Revision != started.Revision+1 {
		t.Fatalf("setup park: %+v", parked)
	}
	_, err = s.StartTaskGuarded(ctx, "work", task.ID, now+3, TaskMutationGuard{RequestID: "client-a-delayed-start", ExpectedRevision: task.Revision})
	if !errors.Is(err, ErrStaleTaskRevision) || !errors.Is(err, ErrStale) {
		t.Fatalf("delayed start conflict: %v", err)
	}
	var conflict *TaskRevisionConflictError
	if !errors.As(err, &conflict) || conflict.Expected != task.Revision || conflict.Current != parked.Revision {
		t.Fatalf("typed conflict: %+v %v", conflict, err)
	}
	after, err := s.InspectTask(ctx, "work", task.ID, now+4)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Parked || after.Revision != parked.Revision || after.Activity != "idle" {
		t.Fatalf("stale start changed the parked task: %+v", after)
	}
}

func TestTaskMutationCommandReplayReturnsRecordedOutcomeWithoutReapplying(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Retry safely", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	guard := TaskMutationGuard{RequestID: "dropped-ack-start", ExpectedRevision: task.Revision}
	first, err := s.StartTaskGuarded(ctx, "work", task.ID, now+1, guard)
	if err != nil {
		t.Fatal(err)
	}
	parked, err := s.ParkTaskGuarded(ctx, "work", task.ID, now+2, TaskMutationGuard{RequestID: "newer-park", ExpectedRevision: first.Revision})
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := s.StartTaskGuarded(ctx, "work", task.ID, now+3, guard)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.Revision != first.Revision || replayed.StartedAt != first.StartedAt || replayed.Parked != first.Parked {
		t.Fatalf("replay did not return the recorded outcome: first=%+v replay=%+v", first, replayed)
	}
	after, err := s.InspectTask(ctx, "work", task.ID, now+4)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Parked || after.Revision != parked.Revision {
		t.Fatalf("replay reapplied start over the newer park: %+v", after)
	}
}

func TestConcurrentIdenticalTaskCommandsReplayOneRecordedOutcome(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Concurrent retry", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	guard := TaskMutationGuard{RequestID: "concurrent-dropped-ack", ExpectedRevision: task.Revision}
	const callers = 8
	start := make(chan struct{})
	outcomes := make(chan WorkTask, callers)
	failures := make(chan error, callers)
	var group sync.WaitGroup
	for range callers {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			updated, callErr := s.StartTaskGuarded(ctx, "work", task.ID, now+1, guard)
			if callErr != nil {
				failures <- callErr
				return
			}
			outcomes <- updated
		}()
	}
	close(start)
	group.Wait()
	close(outcomes)
	close(failures)
	for callErr := range failures {
		t.Fatalf("concurrent exact command retry failed: %v", callErr)
	}
	var first WorkTask
	count := 0
	for outcome := range outcomes {
		count++
		if count == 1 {
			first = outcome
			continue
		}
		if outcome.Revision != first.Revision || outcome.StartedAt != first.StartedAt || outcome.Lifecycle != first.Lifecycle {
			t.Fatalf("concurrent replay returned a different outcome: first=%+v other=%+v", first, outcome)
		}
	}
	if count != callers {
		t.Fatalf("outcome count=%d, want %d", count, callers)
	}
	after, err := s.InspectTask(ctx, "work", task.ID, now+2)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != first.Revision || after.Lifecycle != "active" {
		t.Fatalf("concurrent command applied more than once: %+v", after)
	}
}

func TestTaskMutationCommandReuseWithDifferentPayloadConflicts(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "No confused deputy", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartTaskGuarded(ctx, "work", task.ID, now+1, TaskMutationGuard{RequestID: "same-command", ExpectedRevision: task.Revision}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ParkTaskGuarded(ctx, "work", task.ID, now+2, TaskMutationGuard{RequestID: "same-command", ExpectedRevision: task.Revision + 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("different mutation reuse: %v", err)
	}
	if _, err = s.StartTaskGuarded(ctx, "work", task.ID, now+3, TaskMutationGuard{RequestID: "same-command", ExpectedRevision: task.Revision + 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("different expected revision reuse: %v", err)
	}
	other, err := s.CreateTask(ctx, "work", "other", "Other", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartTaskGuarded(ctx, "work", other.ID, now+4, TaskMutationGuard{RequestID: "same-command", ExpectedRevision: other.Revision}); !errors.Is(err, ErrConflict) {
		t.Fatalf("different task reuse: %v", err)
	}
}

func TestTaskMutationGuardRequiresRevisionAndCommandID(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Guarded", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, guard := range []TaskMutationGuard{{ExpectedRevision: task.Revision}, {RequestID: "missing-revision"}} {
		if _, err = s.StartTaskGuarded(ctx, "work", task.ID, now+1, guard); err == nil {
			t.Fatalf("unguarded mutation accepted with %+v", guard)
		}
	}
	after, err := s.InspectTask(ctx, "work", task.ID, now+2)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision != task.Revision || after.Lifecycle != "open" {
		t.Fatalf("invalid guard mutated task: %+v", after)
	}
}

func TestTaskMutationClosePayloadReuseCannotCollideThroughControlCharacters(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Close payload", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.StartTaskGuarded(ctx, "work", task.ID, now+1, TaskMutationGuard{RequestID: "close-payload-start", ExpectedRevision: task.Revision})
	if err != nil {
		t.Fatal(err)
	}
	guard := TaskMutationGuard{RequestID: "close-payload-command", ExpectedRevision: started.Revision}
	if _, err = s.CloseTaskGuarded(ctx, "work", task.ID, now+2, "a\x00b", "c", guard); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CloseTaskGuarded(ctx, "work", task.ID, now+3, "a", "b\x00c", guard); !errors.Is(err, ErrConflict) {
		t.Fatalf("control-character payload collision was not rejected: %v", err)
	}
}

func TestRecordTurnRequestIDRejectsMismatchedPayload(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Report payload", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.StartTaskGuarded(ctx, "work", task.ID, now+1, TaskMutationGuard{RequestID: "report-start", ExpectedRevision: task.Revision})
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", started.ID, LaunchSpec{Profile: "manual", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t7"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecordTurn(ctx, "work", started.ID, intent.ID, now+2, "turn-reused", "report", "original turn", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecordTurn(ctx, "work", started.ID, intent.ID, now+3, "turn-reused", "report", "changed turn", "", ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatched record-turn request reuse: %v", err)
	}
	if _, err = s.RecordTurn(ctx, "work", started.ID, intent.ID, now+4, "turn-reused", "report", "original turn", "", ""); err != nil {
		t.Fatalf("exact record-turn retry: %v", err)
	}
}

func TestStartedLaunchDeliversPreparedKnowledgeWithoutCallerHandoffState(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create-knowledge-launch", "Knowledge launch", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	started, err := s.StartTaskGuarded(ctx, "work", task.ID, now+1, TaskMutationGuard{RequestID: "knowledge-launch-start", ExpectedRevision: task.Revision})
	if err != nil {
		t.Fatal(err)
	}
	intent, err := s.BeginLaunch(ctx, "work", started.ID, LaunchSpec{Profile: "manual", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: "/tmp/work"})
	if err != nil {
		t.Fatal(err)
	}
	source := ServedSource{SourceType: "memory", Name: "notes", Scope: "space", Revision: 1, Content: "immutable knowledge", ServedAt: now + 2}
	if err = s.RecordServedSnapshots(ctx, "work", 0, started.ID, intent.ID, []ServedSource{source}, ServedSourceAvailable, "0123456789abcdef", now+2); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t7"}); err != nil {
		t.Fatal(err)
	}
	served, err := s.ServedSources(ctx, "work", 0, started.ID, intent.ID)
	if err != nil || len(served) != 1 {
		t.Fatalf("served rows after started launch: %+v %v", served, err)
	}
	if served[0].DeliveryState != ServedSourceDelivered || served[0].DeliveredAt == 0 || served[0].HandoffRef != "0123456789abcdef" || served[0].Content != "immutable knowledge" {
		t.Fatalf("started launch did not derive and deliver the prepared immutable handoff: %+v", served[0])
	}
}
