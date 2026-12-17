package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedBackupRestoreCLIUsesExplicitRuntime(t *testing.T) {
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.Send(context.Background(), "ops", "cli-backup", "cli backup fixture"); err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(root, "backup")
	if err = runBackup("", []string{"--runtime", runtimeDir, "--json", backupDir}); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(root, "restored")
	if err = runRestore("", []string{"--runtime", restored, backupDir}); err != nil {
		t.Fatal(err)
	}
	info, err := store.Inspect(context.Background(), filepath.Join(restored, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Exists || info.UserVersion != store.SchemaVersion || info.Integrity != "ok" || info.SpaceCount != 1 {
		t.Fatalf("CLI restore produced invalid store: %+v", info)
	}
	if wal, statErr := os.Lstat(filepath.Join(restored, "state.sqlite-wal")); statErr == nil && wal.Size() != 0 {
		t.Fatalf("CLI restore left an uncheckpointed SQLite WAL of %d bytes", wal.Size())
	} else if statErr != nil && !os.IsNotExist(statErr) {
		t.Fatalf("inspect restored SQLite WAL: %v", statErr)
	}
}

func TestApprovedBackupCLIParsingFailsClosed(t *testing.T) {
	if err := runBackup("", nil); err == nil || !strings.Contains(err.Error(), "usage: sum backup") {
		t.Fatalf("backup usage error: %v", err)
	}
	if err := runRestore("", []string{"--unknown", "backup"}); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("restore unknown flag error: %v", err)
	}
	if err := runBackup("", []string{"--runtime"}); err == nil || !strings.Contains(err.Error(), "requires a directory") {
		t.Fatalf("backup runtime flag error: %v", err)
	}
	if err := runBackup("", []string{"one", "two"}); err == nil || !strings.Contains(err.Error(), "usage: sum backup") {
		t.Fatalf("backup extra positional error: %v", err)
	}

	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	overlapping := filepath.Join(runtimeDir, "backup")
	if err = runBackup("", []string{"--runtime", runtimeDir, overlapping}); err == nil || !strings.Contains(err.Error(), "outside the source runtime") {
		t.Fatalf("overlapping CLI backup error: %v", err)
	}
	if _, err = os.Lstat(overlapping); !os.IsNotExist(err) {
		t.Fatalf("overlapping CLI backup created output: %v", err)
	}
	notDirectory := filepath.Join(root, "not-a-directory")
	if err = os.WriteFile(notDirectory, []byte("not a backup"), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err = runRestore("", []string{"--runtime", target, notDirectory}); err == nil || !strings.Contains(err.Error(), "backup source is not a directory") {
		t.Fatalf("non-directory CLI restore error: %v", err)
	}
	if _, err = os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("failed CLI restore created target: %v", err)
	}
}
