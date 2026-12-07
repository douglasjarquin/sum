package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestApprovedSkillRootMatchesEquivalentProjectPath(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(filepath.Join(t.TempDir(), "thread.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	project, err := s.SaveProject(ctx, "work", "project-1", "build", root+"/.", 0)
	if err != nil {
		t.Fatal(err)
	}
	if project.Root != root {
		t.Fatalf("project root %q", project.Root)
	}
	source, err := s.SaveSkillSource(ctx, "work", "skill-1", "review", root+"/", "skills/review.md", 0)
	if err != nil {
		t.Fatal(err)
	}
	if source.Root != root {
		t.Fatalf("skill root %q", source.Root)
	}
}
