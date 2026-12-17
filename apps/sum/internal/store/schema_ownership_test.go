package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func writePartialForeignSchemaFixture(t *testing.T, path string, version int64) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE spaces(id,name)`,
		`CREATE TABLE threads(id,space_id,revision)`,
		`CREATE TABLE messages(id,space_id,text)`,
		`CREATE TABLE private_notes(body)`,
		`INSERT INTO private_notes(body) VALUES('do not lose')`,
		fmt.Sprintf(`PRAGMA user_version=%d`, version),
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			t.Fatalf("partial foreign fixture statement %q: %v", statement, err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedInspectRejectsPartialForeignSchemaClaimingSumVersions(t *testing.T) {
	for _, version := range []int64{1, SchemaVersion} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.sqlite")
			writePartialForeignSchemaFixture(t, path, version)
			info, err := Inspect(context.Background(), path)
			if err == nil || !strings.Contains(err.Error(), "recognized sum runtime schema") {
				t.Fatalf("partial foreign schema inspection: %+v %v", info, err)
			}
		})
	}
}

func TestApprovedInspectRejectsUnknownUserTableInVersionedSumSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db := writeSchemaFixture(t, path, initialSchema)
	if _, err := db.Exec(`CREATE TABLE private_notes(body TEXT)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := Inspect(context.Background(), path)
	if err == nil || !strings.Contains(err.Error(), "unexpected user tables") || !strings.Contains(err.Error(), "private_notes") {
		t.Fatalf("versioned schema with an unknown table inspection: %+v %v", info, err)
	}
}

func TestApprovedInspectAcceptsHistoricalSumSchemas(t *testing.T) {
	cases := []struct {
		name    string
		schemas []string
		version int64
	}{
		{name: "v1", schemas: []string{initialSchema}, version: 1},
		{name: "v2", schemas: []string{initialSchema, workSchema}, version: 2},
		{name: "v4", schemas: []string{initialSchema, workSchema, selectionSchema}, version: 4},
		{name: "v5", schemas: []string{initialSchema, workSchema, selectionSchema, candidateConnectionsSchemaV5}, version: 5},
		{name: "v6", schemas: []string{initialSchema, workSchema, selectionSchema, connectionsSchema}, version: 6},
		{name: "v7", schemas: []string{initialSchema, workSchema, selectionSchema, connectionsSchema, routinesSchema}, version: 7},
		{name: "v8", schemas: []string{initialSchema, workSchema, selectionSchema, connectionsSchema, routinesSchema, eventsSchema}, version: 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.sqlite")
			db := writeSchemaFixture(t, path, tc.schemas...)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			info, err := Inspect(context.Background(), path)
			if err != nil || info.UserVersion != tc.version {
				t.Fatalf("historical %s schema inspection: %+v %v", tc.name, info, err)
			}
		})
	}

	t.Run("v9", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state.sqlite")
		database, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = database.Close(); err != nil {
			t.Fatal(err)
		}
		info, err := Inspect(context.Background(), path)
		if err != nil || info.UserVersion != SchemaVersion {
			t.Fatalf("current schema inspection: %+v %v", info, err)
		}
	})
}
