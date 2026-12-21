package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovedAdmissionEffectsSurviveOtherResolutionAndReopen(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, "work", "create", "Repair admission", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := s.SaveSelection(ctx, "work", task.ID, Selection{Role: "worker", State: "completed", HelperState: "completed", ReservationID: "rsv-original", ReservationState: "uncertain", Text: "Shared selection"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.BeginAdmissionEffect(ctx, "work", task.ID, selection.ID, "rsv-original", AdmissionEffect{Operation: "reconcile", Reservation: "rsv-original", Assignment: "task-1-selection", Namespace: "/coordination", Checkout: "/worktree", Task: "task-1", Role: "worker", Template: "grok-4-7-high-worker", Expected: "settled", Claim: "1"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := seedPriorEffect(ctx, s, task.ID, selection.ID, "rsv-original", "effect:00000000000000000000000000000002", AdmissionEffect{Operation: "release", Reservation: "rsv-original", Assignment: "task-1-selection", Namespace: "/coordination", Checkout: "/worktree", Task: "task-1", Role: "worker", Template: "grok-4-7-high-worker", Expected: "released", Claim: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.NoteAdmissionAttempt(ctx, "work", task.ID, selection.ID, "rsv-original", "uncertain", `{"operation":"commit"}`, ""); err != nil {
		t.Fatal(err)
	}
	evidence := AdmissionEffect{Reservation: "rsv-original", Assignment: "task-1-selection", Namespace: "/coordination", Checkout: "/worktree", Task: "task-1", Role: "worker", Template: "grok-4-7-high-worker", Expected: "settled", Claim: "1"}
	if matched, matchErr := s.MatchAdmissionEvidence(ctx, "work", task.ID, selection.ID, evidence); matchErr != nil || !matched {
		t.Fatalf("matching evidence did not resolve its operation: matched=%t %v", matched, matchErr)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seen, err := s.InspectTask(ctx, "work", task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(seen.Selection.AdmissionAttempt, first) || !strings.Contains(seen.Selection.AdmissionAttempt, second) {
		t.Fatalf("matching resolution changed another effect: %s", seen.Selection.AdmissionAttempt)
	}
	if err = s.NoteReservation(ctx, "work", task.ID, selection.ID, "rsv-original", "settled"); err != nil {
		t.Fatal(err)
	}
	if holding, holdErr := s.CheckoutHolding(ctx, "/worktree"); holdErr != nil || !holding {
		t.Fatalf("terminal receipt hid a pending operation: holding=%t %v", holding, holdErr)
	}
	if holding, holdErr := s.ForeignHold(ctx, "/worktree", "rsv-original", 0); holdErr != nil || !holding {
		t.Fatalf("own reservation bypassed a pending operation: holding=%t %v", holding, holdErr)
	}
	if matched, matchErr := s.MatchAdmissionEvidence(ctx, "work", task.ID, selection.ID, evidence); matchErr != nil || matched {
		t.Fatalf("late evidence matched another operation: matched=%t %v", matched, matchErr)
	}
	seen, err = s.InspectTask(ctx, "work", task.ID, 1700000000000)
	if err != nil || !strings.Contains(seen.Selection.AdmissionAttempt, second) {
		t.Fatalf("late resolution cleared another effect: %+v %v", seen.Selection, err)
	}
	duplicate := evidence
	duplicate.Operation = "reconcile"
	third, err := seedPriorEffect(ctx, s, task.ID, selection.ID, "rsv-original", "effect:00000000000000000000000000000003", duplicate)
	if err != nil {
		t.Fatal(err)
	}
	fourth, err := seedPriorEffect(ctx, s, task.ID, selection.ID, "rsv-original", "effect:00000000000000000000000000000004", duplicate)
	if err != nil {
		t.Fatal(err)
	}
	if matched, matchErr := s.MatchAdmissionEvidence(ctx, "work", task.ID, selection.ID, evidence); matchErr == nil || matched {
		t.Fatal("ambiguous evidence resolved one of two identical operations")
	}
	seen, err = s.InspectTask(ctx, "work", task.ID, 1700000000000)
	if err != nil || !strings.Contains(seen.Selection.AdmissionAttempt, third) || !strings.Contains(seen.Selection.AdmissionAttempt, fourth) {
		t.Fatalf("ambiguous evidence cleared an operation: %+v %v", seen.Selection, err)
	}
	if err = s.NotePendingEffect(ctx, "work", task.ID, selection.ID, "rsv-original"); err != nil {
		t.Fatal(err)
	}
	if err = s.NoteAdmissionAttempt(ctx, "work", task.ID, selection.ID, "rsv-original", "settled", `{"operation":"reconcile"}`, ""); err != nil {
		t.Fatal(err)
	}
	seen, err = s.InspectTask(ctx, "work", task.ID, 1700000000000)
	if err != nil || !strings.Contains(seen.Selection.AdmissionAttempt, `"pending_effect":"uncertain"`) {
		t.Fatalf("an unidentifiable legacy effect was erased: %+v %v", seen.Selection, err)
	}
}

func seedPriorEffect(ctx context.Context, s *Store, taskID, selectionID int64, reservation, key string, effect AdmissionEffect) (string, error) {
	encoded, err := json.Marshal(effect)
	if err != nil {
		return "", err
	}
	if err = s.noteAttemptFlag(ctx, "work", taskID, selectionID, reservation, key, string(encoded)); err != nil {
		return "", err
	}
	return key, nil
}
