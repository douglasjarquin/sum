package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedUpdatesAreContiguousAndRejectFutureCursor(t *testing.T) {
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, item := range []struct{ id, text string }{{"send-1", "Inspect the build"}, {"send-2", "Review the logs"}} {
		if _, err = s.Send(ctx, "work", item.id, item.text); err != nil {
			t.Fatal(err)
		}
	}
	updates, err := s.Updates(ctx, "work", 0)
	if err != nil {
		t.Fatal(err)
	}
	if updates.Resnapshot || len(updates.Items) != 2 || updates.Items[0].Sequence != 1 || updates.Items[1].Sequence != 2 {
		t.Fatalf("updates: %+v", updates)
	}
	updates, err = s.Updates(ctx, "work", 3)
	if err != nil {
		t.Fatal(err)
	}
	if !updates.Resnapshot {
		t.Fatalf("future cursor: %+v", updates)
	}
}
