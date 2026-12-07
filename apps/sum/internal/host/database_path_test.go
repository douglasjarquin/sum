package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedHostCreatesPrivateDatabase(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	info, err := os.Stat(filepath.Join(dir, "state.sqlite"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("database permissions: %v %v", info, err)
	}
}

func TestApprovedHostDoesNotFollowDatabaseSymlinks(t *testing.T) {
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
