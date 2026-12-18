package host

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func setupKnowledgeWriteTarget(t *testing.T, h *Host) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.store.EditMemory(ctx, "work", "memory-escape", "notes", "escape probe", "space", "", 0, "tester", "test", 1000); err != nil {
		t.Fatal(err)
	}
	task, err := h.store.CreateTask(ctx, "work", "create-escape", "Escape probe", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, 1001); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: root})
	if err != nil {
		t.Fatal(err)
	}
	return task.ID, intent.ID
}

func TestKnowledgeHandoffWriteRefusesAncestorSymlinkEscape(t *testing.T) {
	h, _ := startDomainTestHost(t)
	ctx := context.Background()
	dir := h.runtimeDir
	outside := t.TempDir()
	taskID, intentID := setupKnowledgeWriteTarget(t, h)
	// Point each ancestor component at the outside directory in turn: the
	// handoff root and the per-task directory must both fail closed.
	for _, ancestor := range []string{
		"knowledge-handoffs",
		filepath.Join("knowledge-handoffs", "task-"+strconv.FormatInt(taskID, 10)),
	} {
		link := filepath.Join(dir, ancestor)
		if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		_, err := h.prepareWorkerServedSources(ctx, "work", t.TempDir(), taskID, intentID)
		if err == nil {
			t.Fatalf("ancestor symlink %s was not refused", ancestor)
		}
		entries, readErr := os.ReadDir(outside)
		if readErr != nil || len(entries) != 0 {
			t.Fatalf("ancestor symlink %s escaped the runtime: entries=%v err=%v", ancestor, entries, readErr)
		}
		if err = os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKnowledgeHandoffWriteRefusesSymlinkAndHardlinkDestinations(t *testing.T) {
	runtimeDir := t.TempDir()
	if err := os.Chmod(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "target.json")
	if err := os.WriteFile(outsideFile, []byte("original outside content"), 0600); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join("knowledge-handoffs", "task-1", "intent-2", "digest.json")
	data := []byte("handoff payload")

	t.Run("final symlink", func(t *testing.T) {
		resetKnowledgeHandoffTree(t, runtimeDir)
		root, err := openKnowledgeRoot(runtimeDir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err = os.MkdirAll(filepath.Join(runtimeDir, filepath.Dir(rel)), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(outsideFile, filepath.Join(runtimeDir, rel)); err != nil {
			t.Fatal(err)
		}
		if err = writeImmutableFile(root, rel, data); err == nil {
			t.Fatal("symlink destination was not refused")
		}
		body, readErr := os.ReadFile(outsideFile)
		if readErr != nil || !bytes.Equal(body, []byte("original outside content")) {
			t.Fatalf("symlink destination write escaped: %q %v", body, readErr)
		}
	})

	t.Run("hardlinked destination", func(t *testing.T) {
		resetKnowledgeHandoffTree(t, runtimeDir)
		root, err := openKnowledgeRoot(runtimeDir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err = os.MkdirAll(filepath.Join(runtimeDir, filepath.Dir(rel)), 0700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(runtimeDir, rel)
		if err = os.WriteFile(target, data, 0600); err != nil {
			t.Fatal(err)
		}
		linkCopy := filepath.Join(runtimeDir, "knowledge-handoffs", "linked-copy.json")
		if err = os.Link(target, linkCopy); err != nil {
			t.Fatal(err)
		}
		if err = writeImmutableFile(root, rel, data); err == nil || !strings.Contains(err.Error(), "hard-linked") {
			t.Fatalf("hardlinked destination was not refused: %v", err)
		}
	})

	t.Run("conflicting existing content", func(t *testing.T) {
		resetKnowledgeHandoffTree(t, runtimeDir)
		root, err := openKnowledgeRoot(runtimeDir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err = os.MkdirAll(filepath.Join(runtimeDir, filepath.Dir(rel)), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(runtimeDir, rel), []byte("different"), 0600); err != nil {
			t.Fatal(err)
		}
		if err = writeImmutableFile(root, rel, data); err == nil {
			t.Fatal("conflicting immutable content was not refused")
		}
	})

	t.Run("identical existing content is idempotent", func(t *testing.T) {
		resetKnowledgeHandoffTree(t, runtimeDir)
		root, err := openKnowledgeRoot(runtimeDir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err = writeImmutableFile(root, rel, data); err != nil {
			t.Fatal(err)
		}
		if err = writeImmutableFile(root, rel, data); err != nil {
			t.Fatalf("identical rewrite was not idempotent: %v", err)
		}
		body, readErr := os.ReadFile(filepath.Join(runtimeDir, rel))
		if readErr != nil || !bytes.Equal(body, data) {
			t.Fatalf("handoff content: %q %v", body, readErr)
		}
	})

	t.Run("insecure ancestor permissions", func(t *testing.T) {
		resetKnowledgeHandoffTree(t, runtimeDir)
		root, err := openKnowledgeRoot(runtimeDir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err = os.MkdirAll(filepath.Join(runtimeDir, filepath.Dir(rel)), 0755); err != nil {
			t.Fatal(err)
		}
		if err = writeImmutableFile(root, rel, data); err == nil || !strings.Contains(err.Error(), "owner-only") {
			t.Fatalf("group-readable ancestor was not refused: %v", err)
		}
	})
}

func resetKnowledgeHandoffTree(t *testing.T, runtimeDir string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(runtimeDir, "knowledge-handoffs")); err != nil {
		t.Fatal(err)
	}
}
