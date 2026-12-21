package host

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// TestMain migrates one empty database through store.Open and seeds every
// database the package's disposable runtimes create with its bytes.
// Migrating an empty database costs most of a second under the race detector,
// and the package creates hundreds of runtimes.
// TestApprovedHostCreatesPrivateDatabase keeps the unseeded creation path.
func TestMain(m *testing.M) {
	seed, err := migratedDatabaseSeed()
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrated database seed:", err)
		os.Exit(1)
	}
	newDatabaseSeedForTest = seed
	os.Exit(m.Run())
}

func migratedDatabaseSeed() ([]byte, error) {
	dir, err := os.MkdirTemp("", "sum-host-seed-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "state.sqlite")
	database, err := store.Open(path)
	if err != nil {
		return nil, err
	}
	if err = database.Close(); err != nil {
		return nil, err
	}
	// The seed is copied outside SQLite, so the main file alone must hold the
	// migrated database. Close is not proof of a checkpoint, so refuse a
	// leftover log rather than copy incomplete bytes. Store.Checkpoint
	// reports the table locked when it runs straight after store.Open.
	for _, sidecar := range []string{path + "-wal", path + "-journal"} {
		if info, statErr := os.Stat(sidecar); statErr == nil && info.Size() > 0 {
			return nil, fmt.Errorf("%s still holds %d bytes after close", sidecar, info.Size())
		} else if statErr != nil && !os.IsNotExist(statErr) {
			return nil, statErr
		}
	}
	return os.ReadFile(path)
}
