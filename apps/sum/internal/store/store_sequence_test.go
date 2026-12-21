package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedSpaceUpdatesAreContiguous(t *testing.T) {
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	for _, item := range []struct {
		space, request, text string
		want                 int64
	}{
		{"work", "one", "Review build", 1}, {"home", "one", "Plan meal", 1}, {"work", "two", "Read logs", 2}, {"home", "two", "Buy groceries", 2},
	} {
		receipt, err := s.Send(ctx, item.space, item.request, item.text)
		if err != nil {
			t.Fatal(err)
		}
		if receipt.Sequence != item.want {
			t.Fatalf("%s: got sequence %d, want %d", item.space, receipt.Sequence, item.want)
		}
	}
}
