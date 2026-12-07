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
	if _, err = db.Exec(`CREATE TABLE messages (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if s, err := Open(path); err == nil {
		s.Close()
		t.Fatal("migration unexpectedly succeeded over incompatible schema")
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
