package store

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func TestApprovedSavedResultView(t *testing.T) {
	path := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db"))
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = s.AddResult(ctx, "work", "result-1", "text", "Build succeeded", "thread:1", "", ""); err != nil {
		t.Fatal(err)
	}
	markdown, err := s.AddResult(ctx, "work", "result-2", "markdown", "# Findings", "thread:1", "remote-host", "/owned/report.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AddResult(ctx, "other", "result-1", "markdown", "# Private", "thread:2", "", ""); err != nil {
		t.Fatal(err)
	}
	view, err := s.SaveView(ctx, "work", "view-1", "reports", "markdown", 0)
	if err != nil {
		t.Fatal(err)
	}
	if view.Revision != 1 {
		t.Fatalf("view: %+v", view)
	}
	repeated, err := s.SaveView(ctx, "work", "view-1", "reports", "markdown", 0)
	if err != nil || !reflect.DeepEqual(repeated, view) {
		t.Fatalf("view retry: %+v %v", repeated, err)
	}
	if _, err := s.SaveView(ctx, "work", "view-1", "reports", "text", 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting view retry: %v", err)
	}
	if _, err = s.SaveView(ctx, "work", "view-2", "reports", "text", 0); !errors.Is(err, ErrStale) {
		t.Fatalf("stale save: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, results, err := s.OpenView(ctx, "work", "reports")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, view) || len(results) != 1 || !reflect.DeepEqual(results[0], markdown) {
		t.Fatalf("reopened: %+v %+v", got, results)
	}
}
