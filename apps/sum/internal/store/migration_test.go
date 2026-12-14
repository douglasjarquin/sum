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

func TestConnectionMigrationFromVersionFourHasEpochScopedSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{initialSchema, workSchema, selectionSchema} {
		if _, err = db.Exec(schema); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var version int
	if err = s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 5 {
		t.Fatalf("migrated version=%d err=%v", version, err)
	}
	var grantColumn int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('action_intents') WHERE name='grant_id'`).Scan(&grantColumn); err != nil || grantColumn != 1 {
		t.Fatalf("action intent grant provenance column count=%d err=%v", grantColumn, err)
	}
	indexRows, err := s.db.Query(`PRAGMA index_list('provider_questions')`)
	if err != nil {
		t.Fatal(err)
	}
	indexNames := make([]string, 0)
	for indexRows.Next() {
		var sequence int
		var name, unique, origin, partial string
		if scanErr := indexRows.Scan(&sequence, &name, &unique, &origin, &partial); scanErr != nil {
			indexRows.Close()
			t.Fatal(scanErr)
		}
		indexNames = append(indexNames, name)
	}
	if closeErr := indexRows.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	questionColumns := 0
	for _, name := range indexNames {
		var columns int
		if scanErr := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_index_info('` + name + `')`).Scan(&columns); scanErr != nil {
			t.Fatal(scanErr)
		}
		if columns == 4 {
			questionColumns = columns
		}
	}
	if questionColumns != 4 {
		t.Fatalf("provider question unique columns=%d", questionColumns)
	}
	for _, column := range []string{"client_id", "auth_endpoint", "token_endpoint", "identity_endpoint", "scopes_json"} {
		var present int
		if err = s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('oauth_attempts') WHERE name=?`, column).Scan(&present); err != nil || present != 1 {
			t.Fatalf("oauth attempt immutable column %s count=%d err=%v", column, present, err)
		}
	}
}
