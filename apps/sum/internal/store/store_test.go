package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestApprovedSendRetrySurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Send(ctx, "work", "request-1", "Investigate the failing build")
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Snapshot(ctx, "work")
	if err != nil || before.ThreadID == 0 {
		t.Fatalf("initial Thread: %+v %v", before, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	again, err := s.Send(ctx, "work", "request-1", "Investigate the failing build")
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatalf("retry returned different receipt: %v, %v", first, again)
	}
	if _, err = s.Send(ctx, "work", "request-1", "Investigate the passing build"); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting retry: %v", err)
	}
	snapshot, err := s.Snapshot(ctx, "work")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ThreadID != before.ThreadID || snapshot.ThreadRevision != before.ThreadRevision || snapshot.Sequence != first.Sequence || len(snapshot.Messages) != 1 || snapshot.Messages[0].Text != "Investigate the failing build" {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}
}
