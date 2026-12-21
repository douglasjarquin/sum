package host

import (
	"context"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedFinishedCleanupDoesNotConsumeFailedReceipt(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	id := startSelectionTask(t, call, "contradictory-settlement")
	checkout := t.TempDir()
	namespace := t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, id, checkout, namespace, root, admission.Active, "contradictory terminal receipt")
	intent := beginQualifiedOwnedLaunch(t, h, id, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root}); err != nil {
		t.Fatal(err)
	}
	task, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	receipt := sharedReceiptJSON(id, assignment, root, namespace, "failed", "1")
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(receipt), completedEnvelope(receipt)}}
	h.SetRoutes(routes)
	req := protocol.Request{Space: "work", TaskID: id, Cwd: root}
	h.settleLaunchReservation(context.Background(), req, task, &intent, "finished")
	if err = h.requireSharedCleanup(context.Background(), req, task, &intent, "finished"); err == nil || !strings.Contains(err.Error(), "uncertain") {
		t.Fatalf("failed receipt was accepted as a settled finish: %v", err)
	}
	for _, args := range routes.args {
		if len(args) > 0 && args[0] == "reconcile" {
			t.Fatalf("contradictory terminal receipt was mutated: %v", args)
		}
	}
	owner, err := h.store.SelectionByReservation(context.Background(), id, "rsv-owned")
	if err != nil || owner == nil || owner.ReservationState != admission.Active {
		t.Fatalf("contradictory receipt changed the local hold: %+v %v", owner, err)
	}
}
