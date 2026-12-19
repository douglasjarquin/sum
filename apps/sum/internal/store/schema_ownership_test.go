package store

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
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

func replaceInitialSchemaStatement(t *testing.T, schema, old, replacement string) string {
	t.Helper()
	if !strings.Contains(schema, old) {
		t.Fatalf("initial schema does not contain expected statement %q", old)
	}
	return strings.Replace(schema, old, replacement, 1)
}

func writeCoreConstraintFixture(t *testing.T, path, schema string, statements []string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		t.Fatalf("core constraint fixture schema: %v", err)
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			db.Close()
			t.Fatalf("core constraint fixture statement %q: %v", statement, err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestApprovedInspectRejectsWeakenedCoreConstraints(t *testing.T) {
	const spacesTable = `CREATE TABLE spaces (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE);`
	const messagesTable = `CREATE TABLE messages (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL REFERENCES spaces(id), text TEXT NOT NULL);`
	cases := []struct {
		name       string
		schema     func(t *testing.T) string
		statements []string
	}{
		{
			name: "partial unique index",
			schema: func(t *testing.T) string {
				schema := replaceInitialSchemaStatement(t, initialSchema, spacesTable, `CREATE TABLE spaces (id INTEGER PRIMARY KEY, name TEXT NOT NULL);`)
				return replaceInitialSchemaStatement(t, schema, `PRAGMA user_version=1;`, "CREATE UNIQUE INDEX fake ON spaces(name) WHERE 0;\nPRAGMA user_version=1;")
			},
			statements: []string{
				`INSERT INTO spaces(id,name) VALUES(1,'duplicate'),(2,'duplicate')`,
			},
		},
		{
			name: "composite primary key",
			schema: func(t *testing.T) string {
				return replaceInitialSchemaStatement(t, initialSchema, spacesTable, `CREATE TABLE spaces (id INTEGER, extra TEXT, name TEXT NOT NULL UNIQUE, PRIMARY KEY(id, extra));`)
			},
			statements: []string{
				`INSERT INTO spaces(id,extra,name) VALUES(1,'first','duplicate-id-one'),(1,'second','duplicate-id-two')`,
			},
		},
		{
			name: "composite foreign key",
			schema: func(t *testing.T) string {
				schema := replaceInitialSchemaStatement(t, initialSchema, spacesTable, `CREATE TABLE spaces (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, UNIQUE(id,name));`)
				return replaceInitialSchemaStatement(t, schema, messagesTable, `CREATE TABLE messages (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL, other TEXT, text TEXT NOT NULL, FOREIGN KEY(space_id,other) REFERENCES spaces(id,name));`)
			},
			statements: []string{
				`PRAGMA foreign_keys=ON`,
				`INSERT INTO spaces(id,name) VALUES(1,'legitimate')`,
				`INSERT INTO messages(id,space_id,other,text) VALUES(1,999,NULL,'orphaned')`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.sqlite")
			writeCoreConstraintFixture(t, path, tc.schema(t), tc.statements)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			info, inspectErr := Inspect(context.Background(), path)
			if inspectErr == nil || !strings.Contains(inspectErr.Error(), "recognized sum runtime schema") {
				t.Fatalf("%s inspection: %+v %v", tc.name, info, inspectErr)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatalf("%s inspection changed database bytes", tc.name)
			}
			for _, suffix := range []string{"-wal", "-shm"} {
				if _, err = os.Lstat(path + suffix); !os.IsNotExist(err) {
					t.Fatalf("%s inspection created database sidecar %s: %v", tc.name, suffix, err)
				}
			}
		})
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
			opened, openErr := Open(path)
			if openErr == nil {
				_ = opened.Close()
				t.Fatal("partial foreign schema opened successfully")
			}
			if !strings.Contains(openErr.Error(), "recognized sum runtime schema") {
				t.Fatalf("partial foreign schema open error: %v", openErr)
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

func TestVersionTenOwnershipRequiresSettlementColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	current, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = current.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"settlement_operation", "settlement_remote_key", "settlement_receipt_json", "settlement_receipt_ref", "settlement_error"} {
		if _, err = db.Exec(`ALTER TABLE provider_questions DROP COLUMN ` + column); err != nil {
			db.Close()
			t.Fatalf("drop provider_questions.%s: %v", column, err)
		}
	}
	if _, err = db.Exec(`ALTER TABLE routine_steps DROP COLUMN settlement_question_id`); err != nil {
		db.Close()
		t.Fatalf("drop routine_steps.settlement_question_id: %v", err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	info, inspectErr := Inspect(context.Background(), path)
	if inspectErr == nil || !strings.Contains(inspectErr.Error(), "missing migration column settlement_operation") {
		t.Fatalf("incomplete v10 inspection was accepted: %+v %v", info, inspectErr)
	}
	reopened, openErr := Open(path)
	if openErr == nil {
		_ = reopened.Close()
		t.Fatal("incomplete v10 database opened successfully")
	}
	if !strings.Contains(openErr.Error(), "missing migration column settlement_operation") {
		t.Fatalf("incomplete v10 open error: %v", openErr)
	}
}
