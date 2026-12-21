package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestApprovedMemoryDecisionChecksRevisionsAndAuthority(t *testing.T) {
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	a, err := s.ProposeMemory(ctx, "work", "proposal-a", "preferences", "Prefer concise summaries", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(ctx, "work", "proposal-a", "Inspect the build"); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-command request collision: %v", err)
	}
	if _, err = s.Send(ctx, "other", "proposal-a", "Inspect the build"); err != nil {
		t.Fatalf("other space: %v", err)
	}
	again, err := s.ProposeMemory(ctx, "work", "proposal-a", "preferences", "Prefer concise summaries", 0)
	if err != nil || again != a {
		t.Fatalf("retry: %+v %v", again, err)
	}
	if _, err = s.ProposeMemory(ctx, "work", "proposal-a", "preferences", "Different", 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting retry: %v", err)
	}
	b, err := s.ProposeMemory(ctx, "work", "proposal-b", "preferences", "Prefer detailed summaries", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AcceptMemory(ctx, "work", a.ID, a.Revision, a.TargetRevision, false); !errors.Is(err, ErrAuthority) {
		t.Fatalf("unauthorized answer: %v", err)
	}
	if err = s.AcceptMemory(ctx, "work", a.ID, a.Revision+1, a.TargetRevision, true); !errors.Is(err, ErrStale) {
		t.Fatalf("stale decision: %v", err)
	}
	if err = s.AcceptMemory(ctx, "work", a.ID, a.Revision, a.TargetRevision, true); err != nil {
		t.Fatal(err)
	}
	if err = s.AcceptMemory(ctx, "work", a.ID, a.Revision, a.TargetRevision, true); !errors.Is(err, ErrStale) {
		t.Fatalf("repeated decision: %v", err)
	}
	if err = s.AcceptMemory(ctx, "work", b.ID, b.Revision, b.TargetRevision, true); !errors.Is(err, ErrStale) {
		t.Fatalf("stale target: %v", err)
	}
	if err = s.RejectMemory(ctx, "work", b.ID, b.Revision, b.TargetRevision, false); !errors.Is(err, ErrAuthority) {
		t.Fatalf("unauthorized rejection: %v", err)
	}
	if err = s.RejectMemory(ctx, "work", b.ID, b.Revision, b.TargetRevision, true); err != nil {
		t.Fatalf("reject stale proposal: %v", err)
	}
	if err = s.RejectMemory(ctx, "work", b.ID, b.Revision, b.TargetRevision, true); !errors.Is(err, ErrStale) {
		t.Fatalf("repeated rejection: %v", err)
	}
	m, err := s.ReadMemory(ctx, "work", "preferences")
	if err != nil {
		t.Fatal(err)
	}
	if m.Content != "Prefer concise summaries" || m.Revision != 1 {
		t.Fatalf("memory: %+v", m)
	}
}
