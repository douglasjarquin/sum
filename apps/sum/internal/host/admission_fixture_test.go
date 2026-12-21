package host

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// openRuntimeDatabaseForTest opens a runtime's database with the pragmas
// store.Open gives the host's own connection: a 5 second busy timeout and
// foreign keys. A served host keeps writing on its own, because its routine
// scheduler opens a write transaction on every tick. A handle without the
// busy timeout gets SQLITE_BUSY the moment one of its writes meets that
// transaction, so a fixture that changes a served runtime's rows must wait for
// SQLite's lock the same way the host's connection does.
func openRuntimeDatabaseForTest(t *testing.T, dir string) *sql.DB {
	t.Helper()
	dsn := url.URL{Scheme: "file", Path: filepath.Join(dir, "state.sqlite"), RawQuery: "_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func seedPriorAdmissionEffect(t *testing.T, h *Host, taskID, selectionID int64, effect store.AdmissionEffect) string {
	t.Helper()
	db := openRuntimeDatabaseForTest(t, h.runtimeDir)
	defer db.Close()
	var attempt string
	err := db.QueryRow(`SELECT admission_attempt FROM work_selections WHERE id=? AND task_id=?`, selectionID, taskID).Scan(&attempt)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]string{}
	if attempt != "" {
		if err = json.Unmarshal([]byte(attempt), &fields); err != nil {
			t.Fatal(err)
		}
	}
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	key := "effect:" + hex.EncodeToString(id[:])
	value, err := json.Marshal(effect)
	if err != nil {
		t.Fatal(err)
	}
	fields[key] = string(value)
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE work_selections SET admission_attempt=? WHERE id=? AND task_id=?`, string(encoded), selectionID, taskID); err != nil {
		t.Fatal(err)
	}
	return key
}
