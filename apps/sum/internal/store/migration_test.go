package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestApprovedFailedMigrationRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "thread.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = migrate(db, initialSchema+"\nCREATE TABLE spaces (id INTEGER);"); err == nil {
		t.Fatal("migration unexpectedly succeeded after the initial schema")
	}
	var version, spaces int
	if err = db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='spaces'`).Scan(&spaces); err != nil {
		t.Fatal(err)
	}
	if version != 0 || spaces != 0 {
		t.Fatalf("partial migration left version=%d spaces=%d", version, spaces)
	}
}
