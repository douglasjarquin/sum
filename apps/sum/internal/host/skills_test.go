package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedSkillSourceIsScopedReadOnlyAndVersioned(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func writeSkillRollbackFixture(t *testing.T, root, relative, original, replacement string) (store.SkillWriteResult, string) {
	t.Helper()
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	result, err := writeSkillAtomically(store.SkillSource{Root: root, RelativePath: relative}, replacement, hashSkillContent([]byte(original)))
	if err != nil {
		t.Fatal(err)
	}
	if result.Restore == nil {
		t.Fatal("skill write did not return a restore callback")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != replacement {
		t.Fatalf("skill replacement was not written: %q %v", data, err)
	}
	return result, path
}

func assertNoSkillTemporaryFiles(t *testing.T, root, relative string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, filepath.Dir(relative)))
	if err != nil {
		t.Fatal(err)
	}
	prefix := "." + filepath.Base(relative) + ".sum-"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			t.Fatalf("temporary skill file survived rollback: %s", entry.Name())
		}
	}
}

func assertSkillFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("skill file content = %q, want %q (err=%v)", data, want, err)
	}
}

func TestApprovedSkillRollbackRestoresOriginalWhenLiveBytesMatchReplacement(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	result, path := writeSkillRollbackFixture(t, root, "SKILL.md", "one", "two")
	if err := result.Restore(); err != nil {
		t.Fatalf("rollback of the replacement failed: %v", err)
	}
	assertSkillFileContent(t, path, "one")
	assertNoSkillTemporaryFiles(t, root, "SKILL.md")
}

func TestApprovedSkillRollbackLeavesOriginalBytesAlreadyInPlace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	result, path := writeSkillRollbackFixture(t, root, "SKILL.md", "one", "two")
	if err := os.WriteFile(path, []byte("one"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := result.Restore(); err != nil {
		t.Fatalf("rollback with original bytes already in place failed: %v", err)
	}
	assertSkillFileContent(t, path, "one")
	assertNoSkillTemporaryFiles(t, root, "SKILL.md")
}

func TestApprovedSkillRollbackRefusesToClobberThirdPartyWrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	result, path := writeSkillRollbackFixture(t, root, "SKILL.md", "one", "two")
	if err := os.WriteFile(path, []byte("third-party"), 0o640); err != nil {
		t.Fatal(err)
	}
	err := result.Restore()
	if err == nil {
		t.Fatal("rollback clobbered a third-party skill write without an error")
	}
	var conflict *store.ContentConflictError
	if !errors.As(err, &conflict) || conflict.ExpectedVersion != hashSkillContent([]byte("two")) || conflict.CurrentVersion != hashSkillContent([]byte("third-party")) {
		t.Fatalf("rollback conflict was not typed with replacement/current versions: %v %#v", err, conflict)
	}
	assertSkillFileContent(t, path, "third-party")
	assertNoSkillTemporaryFiles(t, root, "SKILL.md")
}

func TestApprovedSkillRollbackRefusesNonUTF8ThirdPartyWrite(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	result, path := writeSkillRollbackFixture(t, root, "SKILL.md", "one", "two")
	nonUTF8 := []byte{0xff, 's', 0x00}
	if err := os.WriteFile(path, nonUTF8, 0o640); err != nil {
		t.Fatal(err)
	}
	err := result.Restore()
	if err == nil {
		t.Fatal("rollback clobbered non-UTF-8 third-party skill bytes without an error")
	}
	var conflict *store.ContentConflictError
	if !errors.As(err, &conflict) || conflict.ExpectedVersion != hashSkillContent([]byte("two")) || conflict.CurrentVersion != hashSkillContent(nonUTF8) {
		t.Fatalf("rollback conflict did not hash non-UTF-8 third-party bytes: %v %#v", err, conflict)
	}
	assertSkillFileContent(t, path, string(nonUTF8))
	assertNoSkillTemporaryFiles(t, root, "SKILL.md")
}

func TestApprovedSkillEditJoinsRollbackConflictWhenStoreTransactionFails(t *testing.T) {
	t.Parallel()
	dir := hostDir(t)
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "SKILL.md")
	if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.SaveSkillSource(ctx, "work", "skill-1", "review", root, "SKILL.md", 0); err != nil {
		t.Fatal(err)
	}
	hostDBExec(t, h, `CREATE TABLE sum_test_fail_skill_edit(flag INTEGER NOT NULL)`)
	hostDBExec(t, h, `INSERT INTO sum_test_fail_skill_edit(flag) VALUES(1)`)
	hostDBExec(t, h, `CREATE TRIGGER sum_test_fail_skill_edit_insert BEFORE INSERT ON skill_edit_requests WHEN (SELECT flag FROM sum_test_fail_skill_edit)=1 BEGIN SELECT RAISE(ABORT,'injected skill edit store failure'); END`)
	write := func(source store.SkillSource) (store.SkillWriteResult, error) {
		result, err := writeSkillAtomically(source, "two", hashSkillContent([]byte("one")))
		if err != nil {
			return result, err
		}
		if err := os.WriteFile(path, []byte("third-party"), 0o600); err != nil {
			t.Fatalf("inject third-party skill write: %v", err)
		}
		return result, nil
	}
	_, err = h.store.EditSkillSource(ctx, "work", "skill-edit-store-failure", "review", root, "two", hashSkillContent([]byte("one")), 1, "tester", "test", 1000, write)
	if err == nil {
		t.Fatal("skill edit unexpectedly succeeded while the store insert failed")
	}
	if !strings.Contains(err.Error(), "injected skill edit store failure") || !strings.Contains(err.Error(), "restore skill source file") {
		t.Fatalf("store and rollback errors were not joined: %v", err)
	}
	var conflict *store.ContentConflictError
	if !errors.As(err, &conflict) || conflict.ExpectedVersion != hashSkillContent([]byte("two")) || conflict.CurrentVersion != hashSkillContent([]byte("third-party")) {
		t.Fatalf("joined rollback conflict was not typed with replacement/current versions: %v %#v", err, conflict)
	}
	assertSkillFileContent(t, path, "third-party")
	assertNoSkillTemporaryFiles(t, root, "SKILL.md")
	sources, err := h.store.SkillSources(ctx, "work")
	if err != nil || len(sources) != 1 || sources[0].Revision != 1 || sources[0].ContentHash != hashSkillContent([]byte("one")) {
		t.Fatalf("skill store state changed after store failure: %+v %v", sources, err)
	}
}
