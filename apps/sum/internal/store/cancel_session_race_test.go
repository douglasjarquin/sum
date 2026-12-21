package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedCancelDuringSessionStartupKeepsCancellation(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	receipt, err := s.Send(ctx, "work", "request-1", "Inspect the build")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, receipt.AttemptID, "dispatch-1"); err != nil {
		t.Fatal(err)
	}
	state, err := s.CancelAttempt(ctx, "work", "cancel-1", receipt.AttemptID)
	if err != nil || state != "cancel_requested" {
		t.Fatalf("cancel: %s %v", state, err)
	}
	if err = s.AttachBackendSession(ctx, receipt.AttemptID, "dispatch-1", "session-1"); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishCanceled(ctx, receipt.AttemptID, "session-1"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Attempts) != 1 || snapshot.Attempts[0].State != "canceled" {
		t.Fatalf("unexpected state: %+v", snapshot.Attempts)
	}
}
