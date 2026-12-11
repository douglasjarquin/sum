package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedHCSocketUsesOverrideConfigOrDefault(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("HC_SOCKET", "")
	t.Setenv("HC_SESSION", "review")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
	want := filepath.Join(root, "run", "herdr-core", "review.sock")
	if got, err := localHCSocket(); err != nil || got != want {
		t.Fatalf("default socket %q, error %v", got, err)
	}
	config := filepath.Join(root, "config", "herdr-core", "config.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("socket = '/tmp/hc-review.sock'\nnotes = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := localHCSocket(); err != nil || got != "/tmp/hc-review.sock" {
		t.Fatalf("configured socket %q, error %v", got, err)
	}
	t.Setenv("HC_SOCKET", "/tmp/hc-override.sock")
	if got, err := localHCSocket(); err != nil || got != "/tmp/hc-override.sock" {
		t.Fatalf("override socket %q, error %v", got, err)
	}
	t.Setenv("HC_SOCKET", "")
	if err := os.WriteFile(config, []byte("socket = [\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := localHCSocket(); err == nil {
		t.Fatal("invalid socket configuration was accepted")
	}
	if err := os.WriteFile(config, []byte("socket = '/tmp/hc-review.sock'\nnotes = 'invalid'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := localHCSocket(); err == nil {
		t.Fatal("invalid HC configuration selected a socket")
	}
}
