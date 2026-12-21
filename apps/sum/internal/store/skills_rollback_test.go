package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"
)

func TestApprovedSkillEditRestoresFileWhenStoreCommitFails(t *testing.T) {
	ctx := context.Background()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root := t.TempDir()
	path := filepath.Join(root, "SKILL.md")
	if err = os.WriteFile(path, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveProject(ctx, "work", "project-1", "repo", root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveSkillSource(ctx, "work", "skill-1", "review", root, "SKILL.md", 0); err != nil {
		t.Fatal(err)
	}
	var failCommit atomic.Bool
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = conn.Raw(func(raw any) error {
		hooker, ok := raw.(sqlite.HookRegisterer)
		if !ok {
			return errors.New("sqlite connection does not support commit hooks")
		}
		hooker.RegisterCommitHook(func() int32 {
			if failCommit.Load() {
				return 1
			}
			return 0
		})
		return nil
	}); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	replace := func(content string) error {
		temp := filepath.Join(root, ".SKILL.md.rollback-test.tmp")
		if err := os.WriteFile(temp, []byte(content), 0600); err != nil {
			return err
		}
		return os.Rename(temp, path)
	}
	write := func(current SkillSource) (SkillWriteResult, error) {
		original, err := os.ReadFile(path)
		if err != nil {
			return SkillWriteResult{}, err
		}
		if err = replace("two"); err != nil {
			return SkillWriteResult{}, err
		}
		return SkillWriteResult{ContentHash: memoryContentHash("two"), Restore: func() error {
			return replace(string(original))
		}}, nil
	}
	failCommit.Store(true)
	_, err = s.EditSkillSource(ctx, "work", "skill-edit-commit", "review", root, "two", memoryContentHash("one"), 1, "tester", "test", 1000, write)
	failCommit.Store(false)
	if err == nil {
		t.Fatal("skill edit unexpectedly committed while the commit hook failed")
	}
	data, readErr := os.ReadFile(path)
	if readErr != nil || string(data) != "one" {
		t.Fatalf("original skill bytes were not restored after commit failure: %q %v", data, readErr)
	}
	var revision int64
	var hash string
	if scanErr := s.db.QueryRow(`SELECT revision,content_hash FROM skill_sources WHERE name='review'`).Scan(&revision, &hash); scanErr != nil {
		t.Fatal(scanErr)
	}
	if revision != 1 || hash != memoryContentHash("one") {
		t.Fatalf("store revision/hash changed after commit failure: revision=%d hash=%s", revision, hash)
	}
	if _, err = s.SkillSources(ctx, "work"); err != nil {
		t.Fatalf("store is not readable after rollback: %v", err)
	}
}
