package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedMatchingOutcomeSupersedesPendingContinuation(t *testing.T) {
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
	child, err := s.ContinueAttempt(ctx, "work", "continue-1", first.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishAttempt(ctx, first.AttemptID, "turn-1", "completed"); err != nil {
		t.Fatal(err)
	}
	next, err := s.NextPending(ctx)
	if err != nil || next.ID != 0 {
		t.Fatalf("superseded continuation dispatched: %+v %v", next, err)
	}
	snap, err := s.Snapshot(ctx, "work")
	if err != nil || len(snap.Attempts) != 2 || snap.Attempts[1].ID != child || snap.Attempts[1].State != "canceled" {
		t.Fatalf("attempts: %+v %v", snap.Attempts, err)
	}
}
