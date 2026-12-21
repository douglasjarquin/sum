package host

import (
	"context"
	"errors"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedUncertainAttemptIsNotRedispatched(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx := context.Background()
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := h.store.Send(ctx, "work", "send-1", "Inspect the build")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.BeginDispatch(ctx, receipt.AttemptID, "backend-turn-1"); err != nil {
		t.Fatal(err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	stopped, err := store.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	beforeRestart, err := stopped.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeRestart.Attempts) != 1 || beforeRestart.Attempts[0].State != "uncertain" {
		t.Fatalf("shutdown did not record uncertainty: %+v", beforeRestart.Attempts)
	}
	if err = stopped.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	snap, err := h.store.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Attempts) != 1 || snap.Attempts[0].State != "uncertain" {
		t.Fatalf("attempts: %+v", snap.Attempts)
	}
	if err = h.store.BeginDispatch(ctx, receipt.AttemptID, "backend-turn-1"); !errors.Is(err, store.ErrStale) {
		t.Fatalf("redispatch: %v", err)
	}
	if err = h.store.FinishAttempt(ctx, receipt.AttemptID, "different-turn", "Completed"); !errors.Is(err, store.ErrStale) {
		t.Fatalf("mismatched evidence: %v", err)
	}
	if err = h.store.FinishAttempt(ctx, receipt.AttemptID, "backend-turn-1", "Completed"); err != nil {
		t.Fatal(err)
	}
}
