package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestApprovedCancellationSeparatesRequestFromOutcome(t *testing.T) {
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	pending, err := s.Send(ctx, "work", "send-1", "Inspect the build")
	if err != nil {
		t.Fatal(err)
	}
	state, err := s.CancelAttempt(ctx, "work", "cancel-1", pending.AttemptID)
	if err != nil || state != "canceled" {
		t.Fatalf("pending cancellation: %q %v", state, err)
	}
	repeated, err := s.CancelAttempt(ctx, "work", "cancel-1", pending.AttemptID)
	if err != nil || repeated != state {
		t.Fatalf("cancellation retry: %q %v", repeated, err)
	}
	if err = s.BeginDispatch(ctx, pending.AttemptID, "turn-1"); !errors.Is(err, ErrStale) {
		t.Fatalf("canceled dispatch: %v", err)
	}
	running, err := s.Send(ctx, "work", "send-2", "Review the logs")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, running.AttemptID, "turn-2"); err != nil {
		t.Fatal(err)
	}
	state, err = s.CancelAttempt(ctx, "work", "cancel-2", running.AttemptID)
	if err != nil || state != "cancel_requested" {
		t.Fatalf("active cancellation: %q %v", state, err)
	}
	if err = s.MarkInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Attempts) != 2 || snap.Attempts[0].State != "canceled" || snap.Attempts[1].State != "uncertain" {
		t.Fatalf("attempts: %+v", snap.Attempts)
	}
}
