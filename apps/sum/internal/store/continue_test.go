package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestApprovedExplicitContinuationKeepsOneThread(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	receipt, err := s.Send(ctx, "work", "send-1", "Inspect the build")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, receipt.AttemptID, "backend-turn-1"); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	child, err := s.ContinueAttempt(ctx, "work", "continue-1", receipt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.ContinueAttempt(ctx, "work", "continue-1", receipt.AttemptID)
	if err != nil || again != child {
		t.Fatalf("retry: %d %v", again, err)
	}
	if _, err = s.ContinueAttempt(ctx, "work", "continue-2", receipt.AttemptID); !errors.Is(err, ErrStale) {
		t.Fatalf("second continuation: %v", err)
	}
	snap, err := s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 1 || len(snap.Attempts) != 2 || snap.Attempts[0].State != "uncertain" || snap.Attempts[1].ID != child || snap.Attempts[1].State != "pending" {
		t.Fatalf("snapshot: %+v", snap)
	}
}
