package host

import (
	"context"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedSkillSourceIsScopedReadOnlyAndVersioned(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("# Review\nInspect the diff and report concrete findings.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	socket := filepath.Join(dir, "host.sock")
	ctx := context.Background()
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "save-project", Space: "work", RequestID: "project-1", Name: "app", Root: root}); err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Command: "save-skill-source", Space: "work", RequestID: "skill-1", Name: "review", Root: root, RelativePath: "SKILL.md"}
	if _, err = protocol.Call(ctx, socket, req); err != nil {
		t.Fatal(err)
	}
	if _, err = protocol.Call(ctx, socket, req); err != nil {
		t.Fatal(err)
	}
	result, err := protocol.Call(ctx, socket, protocol.Request{Command: "read-skill", Space: "work", Name: "review"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Skill == nil || result.Skill.Source.Revision != 1 || result.Skill.Content != "# Review\nInspect the diff and report concrete findings.\n" || len(result.Skill.Version) != 64 {
		t.Fatalf("skill: %+v", result.Skill)
	}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "read-skill", Space: "other", Name: "review"}); err == nil {
		t.Fatal("Skill crossed space boundary")
	}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "save-project", Space: "work", RequestID: "project-2", Name: "app", Root: t.TempDir(), TargetRevision: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "read-skill", Space: "work", Name: "review"}); err == nil {
		t.Fatal("Skill remained readable after its project root changed")
	}
	if _, err = protocol.Call(ctx, socket, req); err != nil {
		t.Fatalf("retry must preserve original receipt: %v", err)
	}
}

func TestApprovedSkillSourceCannotEscapeConfiguredRoot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("# External\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "SKILL.md"), filepath.Join(root, "escape.md")); err != nil {
		t.Fatal(err)
	}
	_, err := readSkill(store.SkillSource{Root: root, RelativePath: "escape.md"})
	if err == nil {
		t.Fatal("Skill source escaped its configured root")
	}
}
