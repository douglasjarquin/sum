package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedEngineProfileRequiresPrivateOwnedFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := privateDirectory(dir); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(auth, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := privateFile(auth); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(auth, 0644); err != nil {
		t.Fatal(err)
	}
	if err := privateFile(auth); err == nil {
		t.Fatal("public credential file accepted")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := privateDirectory(dir); err == nil {
		t.Fatal("public profile directory accepted")
	}
}

func TestApprovedEngineModelNameStaysAName(t *testing.T) {
	if !validModel("gpt-6.1-terra") {
		t.Fatal("catalog model rejected")
	}
	for _, name := range []string{"", "../model", "model/name", "model\nother"} {
		if validModel(name) {
			t.Fatalf("unsafe model name accepted: %q", name)
		}
	}
}
