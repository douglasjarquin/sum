package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedPiProfileMustBePrivate(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	backend := &Pi{Node: "/usr/bin/false", Script: filepath.Join(root, "sidecar.ts"), Profile: root, Model: "gpt-6.1-terra"}
	if _, err := backend.Dispatch(context.Background(), Attempt{ID: 1, Message: "Summarize the build"}, func(Event) (string, error) { return "", nil }); err == nil || err.Error() != "Pi profile must be owned by the current user and private" {
		t.Fatalf("public Pi profile guard: %v", err)
	}
}
