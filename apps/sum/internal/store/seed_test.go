package store

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// Most store tests need an empty database at the current schema, not the migrations that build one.
// Creating it through Open runs every migration, which costs most of a second under -race.
// seedMigratedDatabase copies one database that Open migrated earlier in this test process.
// Tests whose subject is migration, schema creation, or schema validation must keep calling Open on a new path.
var migratedSeed struct {
	once  sync.Once
	bytes []byte
	err   error
}

func migratedSeedBytes(t testing.TB) []byte {
	t.Helper()
	migratedSeed.once.Do(func() {
		migratedSeed.bytes, migratedSeed.err = buildMigratedSeed()
	})
	if migratedSeed.err != nil {
		t.Fatalf("build migrated database seed: %v", migratedSeed.err)
	}
	return migratedSeed.bytes
}

func buildMigratedSeed() (seed []byte, err error) {
	dir, err := os.MkdirTemp("", "sum-store-seed-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if removeErr := os.RemoveAll(dir); err == nil {
			err = removeErr
		}
	}()
	path := filepath.Join(dir, "seed.sqlite")
	s, err := Open(path)
	if err != nil {
		return nil, err
	}
	if err = s.Close(); err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		info, statErr := os.Lstat(path + suffix)
		if statErr == nil && info.Size() != 0 {
			return nil, fmt.Errorf("seed database left a non-empty %s sidecar", suffix)
		}
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return nil, statErr
		}
	}
	if seed, err = os.ReadFile(path); err != nil {
		return nil, err
	}
	// SQLite stores user_version as a big-endian integer at header offset 60.
	if len(seed) < 100 || binary.BigEndian.Uint32(seed[60:64]) != SchemaVersion {
		return nil, fmt.Errorf("seed database is not at schema version %d", SchemaVersion)
	}
	return seed, nil
}

// seedMigratedDatabase creates path holding the migrated seed and returns it; it never replaces an existing file.
func seedMigratedDatabase(t testing.TB, path string) string {
	t.Helper()
	seed := migratedSeedBytes(t)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(seed); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// The seed stands in for a fresh database only while migration writes schema and no per-database rows.
func TestMigratedSeedMatchesFreshlyCreatedDatabase(t *testing.T) {
	freshPath := filepath.Join(t.TempDir(), "fresh.sqlite")
	fresh, err := Open(freshPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = fresh.Close(); err != nil {
		t.Fatal(err)
	}
	seededPath := seedMigratedDatabase(t, filepath.Join(t.TempDir(), "seeded.sqlite"))
	describe := func(path string) (int, []string, map[string]int) {
		t.Helper()
		db, openErr := sql.Open("sqlite", path)
		if openErr != nil {
			t.Fatal(openErr)
		}
		defer db.Close()
		var version int
		if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query(`SELECT type,name,tbl_name,COALESCE(sql,'') FROM sqlite_master ORDER BY type,name`)
		if err != nil {
			t.Fatal(err)
		}
		var schema, tables []string
		for rows.Next() {
			var kind, name, table, definition string
			if err = rows.Scan(&kind, &name, &table, &definition); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			schema = append(schema, kind+"|"+name+"|"+table+"|"+definition)
			if kind == "table" {
				tables = append(tables, name)
			}
		}
		if err = rows.Close(); err != nil {
			t.Fatal(err)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		for _, table := range tables {
			var count int
			if err = db.QueryRow(`SELECT COUNT(*) FROM "` + table + `"`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			counts[table] = count
		}
		return version, schema, counts
	}
	freshVersion, freshSchema, freshCounts := describe(freshPath)
	seededVersion, seededSchema, seededCounts := describe(seededPath)
	if freshVersion != SchemaVersion || seededVersion != SchemaVersion {
		t.Fatalf("schema versions fresh=%d seeded=%d want %d", freshVersion, seededVersion, SchemaVersion)
	}
	if !reflect.DeepEqual(freshSchema, seededSchema) {
		t.Fatalf("seeded schema differs from a fresh database:\nfresh=%q\nseeded=%q", freshSchema, seededSchema)
	}
	for table, count := range seededCounts {
		if count != 0 || freshCounts[table] != 0 {
			t.Fatalf("migration wrote rows into %s (fresh=%d seeded=%d); copies of the seed would share them", table, freshCounts[table], count)
		}
	}
}
