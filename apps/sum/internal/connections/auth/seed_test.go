package auth

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// OAuth tests need an empty store at the current schema, not the migrations that build one.
// Creating it through store.Open runs every migration, which costs most of a second under -race.
// seedMigratedStore copies one database that store.Open migrated earlier in this test process
// and opens the copy through the ordinary store.Open, which finds it already current.
// The store package owns the migration tests and the check that such a seed matches a fresh database.
var migratedStoreSeed struct {
	once  sync.Once
	bytes []byte
	err   error
}

func buildMigratedStoreSeed() (seed []byte, err error) {
	dir, err := os.MkdirTemp("", "sum-auth-seed-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if removeErr := os.RemoveAll(dir); err == nil {
			err = removeErr
		}
	}()
	path := filepath.Join(dir, "seed.sqlite")
	st, err := store.Open(path)
	if err != nil {
		return nil, err
	}
	if err = st.Close(); err != nil {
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
	if len(seed) < 100 || binary.BigEndian.Uint32(seed[60:64]) != store.SchemaVersion {
		return nil, fmt.Errorf("seed database is not at schema version %d", store.SchemaVersion)
	}
	return seed, nil
}

// seedMigratedStore creates path holding the migrated seed and opens it; it never replaces an existing file.
func seedMigratedStore(t testing.TB, path string) *store.Store {
	t.Helper()
	migratedStoreSeed.once.Do(func() {
		migratedStoreSeed.bytes, migratedStoreSeed.err = buildMigratedStoreSeed()
	})
	if migratedStoreSeed.err != nil {
		t.Fatalf("build migrated store seed: %v", migratedStoreSeed.err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(migratedStoreSeed.bytes); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}
