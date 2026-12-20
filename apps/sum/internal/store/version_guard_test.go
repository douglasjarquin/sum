package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestApprovedUnsupportedDatabaseVersionFailsClosedWithoutMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA user_version=99`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Open(path); err == nil || !strings.Contains(err.Error(), "unsupported database version 99") || !strings.Contains(err.Error(), "supports at most schema version "+strconv.FormatInt(SchemaVersion, 10)) || !strings.Contains(err.Error(), "upgrade sum") {
		t.Fatalf("unsupported open error: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeHash := sha256.Sum256(before)
	afterHash := sha256.Sum256(after)
	if beforeHash != afterHash {
		t.Fatalf("unsupported database bytes mutated: %s -> %s", hex.EncodeToString(beforeHash[:]), hex.EncodeToString(afterHash[:]))
	}
	info, inspectErr := Inspect(context.Background(), path)
	if inspectErr == nil || !strings.Contains(inspectErr.Error(), "unsupported database version 99") || info.UserVersion != 99 {
		t.Fatalf("inspect unsupported database: %+v %v", info, inspectErr)
	}
}

func TestApprovedUnsupportedRollbackJournalDatabaseBytesRemainUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unsupported.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA journal_mode=DELETE; PRAGMA user_version=99; CREATE TABLE evidence(id INTEGER PRIMARY KEY); INSERT INTO evidence(id) VALUES(1);`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	var mode string
	if err = db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if mode != "delete" {
		t.Fatalf("fixture journal mode %q", mode)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Open(path); err == nil || !strings.Contains(err.Error(), "unsupported database version 99") {
		t.Fatalf("unsupported open error: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	beforeHash := sha256.Sum256(before)
	afterHash := sha256.Sum256(after)
	if beforeHash != afterHash {
		t.Fatalf("unsupported rollback-journal database mutated before the version guard: %s -> %s", hex.EncodeToString(beforeHash[:]), hex.EncodeToString(afterHash[:]))
	}
	if _, err = os.Lstat(path + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("unsupported open created a WAL file: %v", err)
	}
}

func TestApprovedInspectCountsOnlyOpenAndActiveTasks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	database, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	openTask, err := database.CreateTask(ctx, "ops", "inspect-open", "Open task", "on-request", 1)
	if err != nil {
		t.Fatal(err)
	}
	droppedTask, err := database.CreateTask(ctx, "ops", "inspect-dropped", "Dropped task", "on-request", 2)
	if err != nil {
		t.Fatal(err)
	}
	activeTask, err := database.CreateTask(ctx, "ops", "inspect-active", "Active task", "on-request", 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = startStoreTaskForTest(database, ctx, "ops", activeTask.ID, 3); err != nil {
		t.Fatal(err)
	}
	doneTask, err := database.CreateTask(ctx, "ops", "inspect-done", "Done task", "on-request", 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = startStoreTaskForTest(database, ctx, "ops", doneTask.ID, 5); err != nil {
		t.Fatal(err)
	}
	if _, err = closeStoreTaskForTest(database, ctx, "ops", doneTask.ID, 6, "test evidence", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err = dropStoreTaskForTest(database, ctx, "ops", droppedTask.ID, 7); err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := Inspect(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if info.ActiveTaskCount != 2 {
		t.Fatalf("active task count=%d, want the open and active tasks only; open=%d dropped=%d active=%d done=%d info=%+v", info.ActiveTaskCount, openTask.ID, droppedTask.ID, activeTask.ID, doneTask.ID, info)
	}
}

func directoryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestApprovedInspectUsesIsolatedCopyWithoutTargetSidecars(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.sqlite")
	database, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	before := directoryNames(t, dir)
	info, err := Inspect(context.Background(), path)
	if err != nil || !info.Exists || info.UserVersion != SchemaVersion {
		t.Fatalf("isolated inspection failed: %+v %v", info, err)
	}
	if after := directoryNames(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatalf("inspection changed target directory entries: before=%v after=%v", before, after)
	}
}

func TestApprovedInspectRejectsForeignSchemaClaimingSupportedVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE foreign_data (id INTEGER PRIMARY KEY, body TEXT)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err = db.Exec(`PRAGMA user_version=9`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := Inspect(context.Background(), path)
	if err == nil || !strings.Contains(err.Error(), "recognized sum runtime schema") {
		t.Fatalf("foreign schema inspection: %+v %v", info, err)
	}
}

func TestApprovedInspectRejectsSchemaElevenWithCorruptMutationReceiptShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	database, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`ALTER TABLE work_mutation_requests DROP COLUMN response_json`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := Inspect(context.Background(), path)
	if err == nil || !strings.Contains(err.Error(), "work_mutation_requests") || !strings.Contains(err.Error(), "response_json") {
		t.Fatalf("corrupt v11 mutation receipt shape was accepted: %+v %v", info, err)
	}
}
