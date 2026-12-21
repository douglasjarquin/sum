package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovedLongSocketPathFailsBeforeMigration(t *testing.T) {
	t.Parallel()
	parent, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	dir := filepath.Join(parent, strings.Repeat("a", 100))
	if h, err := Open(dir); err == nil {
		h.Close()
		t.Fatal("oversized socket path was accepted")
	}
	if _, err = os.Stat(filepath.Join(dir, "state.sqlite")); !os.IsNotExist(err) {
		t.Fatalf("database was created before path validation: %v", err)
	}
}
