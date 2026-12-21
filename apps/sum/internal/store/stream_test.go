package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestApprovedAssistantStreamIsOrderedAndResumable(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "state.sqlite"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sent, err := s.Send(ctx, "work", "message-1", "Summarize the build")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.BeginDispatch(ctx, sent.AttemptID, "turn-1"); err != nil {
		t.Fatal(err)
	}
	if err = s.AppendAssistantChunk(ctx, sent.AttemptID, "turn-1", 1, "The build "); err != nil {
		t.Fatal(err)
	}
	if err = s.AppendAssistantChunk(ctx, sent.AttemptID, "turn-1", 1, "The build "); err != nil {
		t.Fatal(err)
	}
	if err = s.AppendAssistantChunk(ctx, sent.AttemptID, "turn-1", 1, "A build "); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed chunk: %v", err)
	}
	if err = s.AppendAssistantChunk(ctx, sent.AttemptID, "turn-1", 3, "passed."); !errors.Is(err, ErrStale) {
		t.Fatalf("gap: %v", err)
	}
	if err = s.AppendAssistantChunk(ctx, sent.AttemptID, "other-turn", 2, "passed."); !errors.Is(err, ErrStale) {
		t.Fatalf("wrong turn: %v", err)
	}
	if err = s.AppendAssistantChunk(ctx, sent.AttemptID, "turn-1", 2, "passed."); err != nil {
		t.Fatal(err)
	}
	snap, err := s.Snapshot(ctx, "work")
	if err != nil || len(snap.Attempts) != 1 || snap.Attempts[0].Text != "The build passed." {
		t.Fatalf("stream: %+v %v", snap, err)
	}
	if err = s.MarkInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.AppendAssistantChunk(ctx, sent.AttemptID, "turn-1", 3, " Again."); !errors.Is(err, ErrStale) {
		t.Fatalf("uncertain attempt accepted new chunk: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snap, err = s.Snapshot(ctx, "work")
	if err != nil || len(snap.Attempts) != 1 || snap.Attempts[0].Text != "The build passed." || snap.Attempts[0].State != "uncertain" {
		t.Fatalf("restored stream: %+v %v", snap, err)
	}
}
