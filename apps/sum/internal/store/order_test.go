package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestApprovedDecisionOrderBound(t *testing.T) {
	for first := 0; first < 2; first++ {
		t.Run(string(rune('A'+first)), func(t *testing.T) {
			s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			ctx := context.Background()
			a, err := s.ProposeMemory(ctx, "work", "a", "preferences", "Prefer concise summaries", 0)
			if err != nil {
				t.Fatal(err)
			}
			b, err := s.ProposeMemory(ctx, "work", "b", "preferences", "Prefer detailed summaries", 0)
			if err != nil {
				t.Fatal(err)
			}
			decisions := []Decision{a, b}
			winner, loser := decisions[first], decisions[1-first]
			if err = s.AcceptMemory(ctx, "work", winner.ID, winner.Revision, winner.TargetRevision, true); err != nil {
				t.Fatal(err)
			}
			if err = s.AcceptMemory(ctx, "work", loser.ID, loser.Revision, loser.TargetRevision, true); !errors.Is(err, ErrStale) {
				t.Fatalf("stale competing decision: %v", err)
			}
			if err = s.AcceptMemory(ctx, "work", winner.ID, winner.Revision, winner.TargetRevision, true); !errors.Is(err, ErrStale) {
				t.Fatalf("repeated decision: %v", err)
			}
			m, err := s.ReadMemory(ctx, "work", "preferences")
			if err != nil {
				t.Fatal(err)
			}
			if m.Content != winner.Content || m.Revision != 1 {
				t.Fatalf("memory: %+v", m)
			}
		})
	}
}
