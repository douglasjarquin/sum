package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestApprovedStoreDoesNotInitializeAnUnrelatedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "other.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE notes (body TEXT); INSERT INTO notes(body) VALUES('Keep this note')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if opened, err := Open(path); err == nil {
		opened.Close()
		t.Fatal("unrelated database was initialized")
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var note string
	if err = db.QueryRow(`SELECT body FROM notes`).Scan(&note); err != nil || note != "Keep this note" {
		t.Fatalf("existing data changed: %q %v", note, err)
	}
	var count int
	if err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='spaces'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected app schema: %d %v", count, err)
	}
}
