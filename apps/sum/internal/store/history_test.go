package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
)

func TestApprovedDispatchRestoresCompletedThreadHistoryInItsSpace(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Send(ctx, "work", "send-1", "Which tests passed?")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, first.AttemptID, "turn-1"); err != nil {
		t.Fatal(err)
	}
	if err = s.AppendAssistantChunk(ctx, first.AttemptID, "turn-1", 1, "The unit tests passed."); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishAttempt(ctx, first.AttemptID, "turn-1", "completed"); err != nil {
		t.Fatal(err)
	}
	canceled, err := s.Send(ctx, "work", "send-2", "Do not run this request")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CancelAttempt(ctx, "work", "cancel-1", canceled.AttemptID); err != nil {
		t.Fatal(err)
	}
	other, err := s.Send(ctx, "other", "send-3", "Private unrelated context")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, other.AttemptID, "turn-other"); err != nil {
		t.Fatal(err)
	}
	if err = s.AppendAssistantChunk(ctx, other.AttemptID, "turn-other", 1, "Private unrelated response"); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishAttempt(ctx, other.AttemptID, "turn-other", "completed"); err != nil {
		t.Fatal(err)
	}
	pending, err := s.Send(ctx, "work", "send-4", "Summarize those results.")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.NextPending(ctx)
	want := []engine.Message{{Role: "user", Text: "Which tests passed?"}, {Role: "assistant", Text: "The unit tests passed."}}
	if err != nil || got.ID != pending.AttemptID || !reflect.DeepEqual(got.History, want) {
		t.Fatalf("context: %+v %v", got, err)
	}
}
