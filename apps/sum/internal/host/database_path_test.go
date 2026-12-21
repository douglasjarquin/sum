package host

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// TestApprovedHostCreatesPrivateDatabase is the package's one unseeded
// creation: it stays serial while it clears the TestMain seed, so Open creates
// an empty database and migrates it through store.Open itself.
func TestApprovedHostCreatesPrivateDatabase(t *testing.T) {
	seed := newDatabaseSeedForTest
	newDatabaseSeedForTest = nil
	t.Cleanup(func() { newDatabaseSeedForTest = seed })
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "state.sqlite"))
	if err != nil || info.Mode().Perm() != 0600 {
		h.Close()
		t.Fatalf("database permissions: %v %v", info, err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var version int
	if err = database.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != store.SchemaVersion {
		t.Fatalf("fresh database schema version=%d err=%v, want %d", version, err, store.SchemaVersion)
	}
}

func TestApprovedHostDoesNotFollowDatabaseSymlinks(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	target := filepath.Join(t.TempDir(), "notes.txt")
	original := []byte("Keep this note\n")
	if err = os.WriteFile(target, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(target, filepath.Join(dir, "state.sqlite")); err != nil {
		t.Fatal(err)
	}
	if h, err := Open(dir); err == nil {
		h.Close()
		t.Fatal("database symlink accepted")
	} else if err.Error() != "database must be an owner-only regular file" {
		t.Fatalf("database path guard: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != string(original) {
		t.Fatalf("target changed: %q %v", data, err)
	}
}
