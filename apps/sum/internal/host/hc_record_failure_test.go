package host

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedFailedLaunchRecordDoesNotSettle(t *testing.T) {
	t.Parallel()
	h, dir, call, _ := serveSelection(t)
	defer h.Close()
	id := startSelectionTask(t, call, "failed-launch-record")
	checkout, namespace := t.TempDir(), t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	saveOwnedSelection(t, h, id, checkout, namespace, root, admission.Active, "failed launch record")
	intent := beginQualifiedOwnedLaunch(t, h, id, root)
	task, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TRIGGER reject_launch_record BEFORE UPDATE ON work_intents BEGIN SELECT RAISE(ABORT, 'launch write failed'); END`); err != nil {
		t.Fatal(err)
	}
	routes := &scriptedRoutes{}
	h.SetRoutes(routes)
	err = h.recordLaunchResultFailure(context.Background(), protocol.Request{Space: "work", TaskID: id}, task, &intent, store.LaunchRecord{Kind: "ambiguous", Address: "t7"}, "ambiguous", errors.New("readback failed"))
	if err == nil || !strings.Contains(err.Error(), "launch write failed") {
		t.Fatalf("recording failure was not returned: %v", err)
	}
	if len(routes.args) != 0 {
		t.Fatalf("settlement followed a failed record: %v", routes.args)
	}
}
