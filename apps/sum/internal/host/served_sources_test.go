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

// TestKnowledgeHandoffCleanupRefusesReplacedAncestorSymlink reproduces the
// Round 2 probe exactly: after preparing a handoff, the intent directory is
// replaced with a symlink to an external directory containing a same-name
// sentinel file. The cleanup must refuse the swap and the external sentinel
// must survive untouched.
func TestKnowledgeHandoffCleanupRefusesReplacedAncestorSymlink(t *testing.T) {
	h, _ := startDomainTestHost(t)
	ctx := context.Background()
	taskID, intentID := setupKnowledgeWriteTarget(t, h)
	handoff, err := h.prepareWorkerServedSources(ctx, "work", t.TempDir(), taskID, intentID)
	if err != nil || handoff.Path == "" {
		t.Fatalf("prepare handoff: %+v %v", handoff, err)
	}
	original, err := os.ReadFile(handoff.Path)
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	sentinel := filepath.Join(outside, filepath.Base(handoff.Path))
	if err = os.WriteFile(sentinel, original, 0600); err != nil {
		t.Fatal(err)
	}
	// Replace the intent directory with a symlink into the external directory.
	// Even though the sentinel content is byte-identical to the artifact, the
	// swapped ancestor must refuse the entire cleanup.
	intentDir := filepath.Dir(handoff.Path)
	if err = os.RemoveAll(intentDir); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, intentDir); err != nil {
		t.Fatal(err)
	}
	removeKnowledgeHandoffArtifact(h.runtimeDir, handoff.Path)
	body, readErr := os.ReadFile(sentinel)
	if readErr != nil || !bytes.Equal(body, original) {
		t.Fatalf("cleanup followed the replaced ancestor and destroyed the external sentinel: %q %v", body, readErr)
	}
	if entries, dirErr := os.ReadDir(outside); dirErr != nil || len(entries) != 1 {
		t.Fatalf("external directory mutated: entries=%v err=%v", entries, dirErr)
	}
}

// TestKnowledgeHandoffCleanupRemovesGenuineArtifact proves the normal nonstart
// path still removes the artifact and prunes its empty private directories.
func TestKnowledgeHandoffCleanupRemovesGenuineArtifact(t *testing.T) {
	h, _ := startDomainTestHost(t)
	ctx := context.Background()
	taskID, intentID := setupKnowledgeWriteTarget(t, h)
	handoff, err := h.prepareWorkerServedSources(ctx, "work", t.TempDir(), taskID, intentID)
	if err != nil || handoff.Path == "" {
		t.Fatalf("prepare handoff: %+v %v", handoff, err)
	}
	removeKnowledgeHandoffArtifact(h.runtimeDir, handoff.Path)
	if _, statErr := os.Lstat(handoff.Path); !os.IsNotExist(statErr) {
		t.Fatalf("genuine artifact was not removed: %v", statErr)
	}
	intentDir := filepath.Dir(handoff.Path)
	if _, statErr := os.Lstat(intentDir); !os.IsNotExist(statErr) {
		t.Fatalf("empty intent directory was not pruned: %v", statErr)
	}
	if _, statErr := os.Lstat(filepath.Dir(intentDir)); !os.IsNotExist(statErr) {
		t.Fatalf("empty task directory was not pruned: %v", statErr)
	}
	// The handoff root itself always survives pruning.
	if info, statErr := os.Lstat(filepath.Join(h.runtimeDir, "knowledge-handoffs")); statErr != nil || !info.IsDir() {
		t.Fatalf("handoff root was pruned: %v", statErr)
	}
}

// TestKnowledgeHandoffCleanupRefusesSubstitutedContent proves a file whose
// bytes no longer match its content-addressed name is never unlinked, even
// inside an untouched directory chain.
func TestKnowledgeHandoffCleanupRefusesSubstitutedContent(t *testing.T) {
	h, _ := startDomainTestHost(t)
	ctx := context.Background()
	taskID, intentID := setupKnowledgeWriteTarget(t, h)
	handoff, err := h.prepareWorkerServedSources(ctx, "work", t.TempDir(), taskID, intentID)
	if err != nil || handoff.Path == "" {
		t.Fatalf("prepare handoff: %+v %v", handoff, err)
	}
	original, err := os.ReadFile(handoff.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(handoff.Path, []byte("substituted content"), 0600); err != nil {
		t.Fatal(err)
	}
	removeKnowledgeHandoffArtifact(h.runtimeDir, handoff.Path)
	body, readErr := os.ReadFile(handoff.Path)
	if readErr != nil || !bytes.Equal(body, []byte("substituted content")) {
		t.Fatalf("substituted artifact was unlinked: %q %v", body, readErr)
	}
	// Restore the original bytes and add a hard-linked twin: the multi-link
	// file is not the immutable single-link artifact and must survive as well.
	if err = os.WriteFile(handoff.Path, original, 0600); err != nil {
		t.Fatal(err)
	}
	twin := filepath.Join(t.TempDir(), "twin.json")
	if err = os.Link(handoff.Path, twin); err != nil {
		t.Fatal(err)
	}
	removeKnowledgeHandoffArtifact(h.runtimeDir, handoff.Path)
	if _, statErr := os.Lstat(handoff.Path); statErr != nil {
		t.Fatalf("hard-linked artifact was unlinked: %v", statErr)
	}
}
