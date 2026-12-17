package runlock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedCanonicalPathResolvesExistingAncestors(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	got, err := CanonicalPath(filepath.Join(alias, "missing", "nested"))
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(real, "missing", "nested")
	if got != want {
		t.Fatalf("canonical path=%q, want %q", got, want)
	}
	leaf := filepath.Join(real, "leaf")
	if err := os.Mkdir(leaf, 0700); err != nil {
		t.Fatal(err)
	}
	leafAlias := filepath.Join(root, "leaf-alias")
	if err := os.Symlink(leaf, leafAlias); err != nil {
		t.Fatal(err)
	}
	got, err = CanonicalPath(leafAlias)
	if err != nil {
		t.Fatal(err)
	}
	if got != leaf {
		t.Fatalf("canonical leaf=%q, want %q", got, leaf)
	}
}

func TestApprovedRuntimeTransitionLockSharedExclusion(t *testing.T) {
	runtimeDir := filepath.Join(t.TempDir(), "runtime")
	exclusive, err := Acquire(runtimeDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Acquire(runtimeDir, false); !errors.Is(err, ErrContended) {
		t.Fatalf("shared acquisition during exclusive lock: %v", err)
	}
	if err = Release(exclusive); err != nil {
		t.Fatal(err)
	}
	shared, err := Acquire(runtimeDir, false)
	if err != nil {
		t.Fatal(err)
	}
	secondShared, err := Acquire(runtimeDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Acquire(runtimeDir, true); !errors.Is(err, ErrContended) {
		t.Fatalf("exclusive acquisition during shared locks: %v", err)
	}
	if err = Release(secondShared); err != nil {
		t.Fatal(err)
	}
	if err = Release(shared); err != nil {
		t.Fatal(err)
	}
}
