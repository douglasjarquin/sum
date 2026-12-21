package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedHostDoesNotFollowLockSymlinks(t *testing.T) {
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
	if err = os.Symlink(target, filepath.Join(dir, "host.lock")); err != nil {
		t.Fatal(err)
	}
	if h, err := Open(dir); err == nil {
		h.Close()
		t.Fatal("lock symlink accepted")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != string(original) {
		t.Fatalf("target changed: %q %v", data, err)
	}
}
