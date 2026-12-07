package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedModelConfigurationDoesNotFollowSymlink(t *testing.T) {
	profile := t.TempDir()
	target := filepath.Join(t.TempDir(), "notes.txt")
	original := []byte("Keep this note\n")
	if err := os.WriteFile(target, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(profile, "model")); err != nil {
		t.Fatal(err)
	}
	if err := writeModel(profile, "gpt-6.1-terra"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != string(original) {
		t.Fatalf("target changed: %q %v", data, err)
	}
	info, err := os.Lstat(filepath.Join(profile, "model"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatalf("model file: %v %v", info, err)
	}
}

func TestApprovedLoginDoesNotFollowCredentialSymlink(t *testing.T) {
	base := t.TempDir()
	profile := filepath.Join(base, "sum", "engine")
	if err := os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "notes.txt")
	original := []byte("Keep this note\n")
	if err := os.WriteFile(target, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(profile, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := loginEngine(base, "gpt-6.1-terra"); err == nil || err.Error() != "engine file must be owned by the current user and private" {
		t.Fatalf("credential guard: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != string(original) {
		t.Fatalf("target changed: %q %v", data, err)
	}
}
