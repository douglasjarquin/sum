package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestApprovedUnrelatedSchemaObjectsArePreserved(t *testing.T) {
	for _, fixture := range []struct{ name, ddl string }{{"view", "CREATE VIEW notes AS SELECT 'Keep this note' AS body"}, {"sqlite-like table", "CREATE TABLE sqliteNotes (body TEXT)"}} {
		t.Run(fixture.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "other.sqlite")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(fixture.ddl); err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			if opened, err := Open(path); err == nil {
				opened.Close()
				t.Fatal("unrelated schema was initialized")
			}
			db, err = sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var count int
			if err = db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name IN ('notes','sqliteNotes')`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("unrelated schema changed: %d %v", count, err)
			}
		})
	}
}
