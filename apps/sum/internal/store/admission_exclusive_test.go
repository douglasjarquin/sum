package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedLegacyEffectBlocksAdmissionSubmission(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	task, err := s.CreateTask(ctx, "work", "create", "Repair admission", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	sel, err := s.SaveSelection(ctx, "work", task.ID, Selection{Role: "worker", State: "completed", HelperState: "completed", ReservationID: "rsv-original", ReservationState: "uncertain", Text: "Shared selection"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.NotePendingEffect(ctx, "work", task.ID, sel.ID, "rsv-original"); err != nil {
		t.Fatal(err)
	}
	effect := AdmissionEffect{Operation: "commit", Reservation: "rsv-original", Assignment: "task-1-selection", Namespace: "/coordination", Checkout: "/worktree", Task: "task-1", Role: "worker", Template: "pin", Expected: "active", Claim: "1"}
	if _, err = s.BeginAdmissionEffect(ctx, "work", task.ID, sel.ID, "rsv-original", effect); err == nil {
		t.Fatal("legacy pending effect did not block submission")
	}
}
