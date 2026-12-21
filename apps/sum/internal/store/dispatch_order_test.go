package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedUnknownAttemptBlocksUnrelatedDispatchUntilExplicitContinuation(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, err := s.Send(ctx, "work", "send-1", "Inspect the build")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, first.AttemptID, "turn-1"); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkUncertain(ctx, first.AttemptID, "turn-1"); err != nil {
		t.Fatal(err)
	}
	later, err := s.Send(ctx, "work", "send-2", "Summarize the result")
	if err != nil {
		t.Fatal(err)
	}
	if next, err := s.NextPending(ctx); err != nil || next.ID != 0 {
		t.Fatalf("unrelated work bypassed uncertainty: %+v %v", next, err)
	}
	other, err := s.Send(ctx, "other", "send-3", "Review the tests")
	if err != nil {
		t.Fatal(err)
	}
	next, err := s.NextPending(ctx)
	if err != nil || next.ID != other.AttemptID {
		t.Fatalf("other space blocked: %+v %v", next, err)
	}
	if _, err = s.CancelAttempt(ctx, "other", "cancel-1", other.AttemptID); err != nil {
		t.Fatal(err)
	}
	child, err := s.ContinueAttempt(ctx, "work", "continue-1", first.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	next, err = s.NextPending(ctx)
	if err != nil || next.ID != child {
		t.Fatalf("continuation not prioritized: %+v %v", next, err)
	}
	if _, err = s.CancelAttempt(ctx, "work", "cancel-2", child); err != nil {
		t.Fatal(err)
	}
	if next, err = s.NextPending(ctx); err != nil || next.ID != 0 {
		t.Fatalf("canceled continuation cleared uncertainty: %+v %v", next, err)
	}
	child, err = s.ContinueAttempt(ctx, "work", "continue-2", first.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, child, "turn-2"); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkUncertain(ctx, child, "turn-2"); err != nil {
		t.Fatal(err)
	}
	grandchild, err := s.ContinueAttempt(ctx, "work", "continue-3", child)
	if err != nil {
		t.Fatal(err)
	}
	next, err = s.NextPending(ctx)
	if err != nil || next.ID != grandchild {
		t.Fatalf("nested continuation blocked: %+v %v", next, err)
	}
	if err = s.BeginDispatch(ctx, grandchild, "turn-3"); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishAttempt(ctx, grandchild, "turn-3", "completed"); err != nil {
		t.Fatal(err)
	}
	next, err = s.NextPending(ctx)
	if err != nil || next.ID != later.AttemptID {
		t.Fatalf("work not unblocked after completion: %+v %v", next, err)
	}
}
