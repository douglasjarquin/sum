package host

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func seedPriorAdmissionEffect(t *testing.T, h *Host, taskID, selectionID int64, effect store.AdmissionEffect) string {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(h.runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var attempt string
	if err = db.QueryRow(`SELECT admission_attempt FROM work_selections WHERE id=? AND task_id=?`, selectionID, taskID).Scan(&attempt); err != nil {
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
