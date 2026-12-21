package host

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func explicitActiveFixture(t *testing.T, operation string, wrongClaim bool) (*Host, protocol.Request, *scriptedRoutes) {
	t.Helper()
	h, _, call, launcher := serveSelection(t)
	t.Cleanup(func() { _ = h.Close() })
	id := startSelectionTask(t, call, "explicit-active")
	checkout, namespace := t.TempDir(), t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, id, checkout, namespace, root, admission.Active, "active receipt")
	task, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	attempt := fmt.Sprintf(`{"assignment":%q,"role":"worker","template":"grok-4-7-high-worker","checkout":%q,"namespace":%q,"policy_path":"/policy"}`, assignment, root, namespace)
	if err = h.store.NoteAdmissionAttempt(context.Background(), "work", id, task.Selection.ID, "rsv-owned", admission.Active, attempt, namespace); err != nil {
		t.Fatal(err)
	}
	intent := beginQualifiedOwnedLaunch(t, h, id, root)
	if err = h.store.RecordLaunch(context.Background(), intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: root, Account: "scripted-account", Pending: true}); err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	effect := store.AdmissionEffect{Operation: operation, Reservation: "rsv-owned", Assignment: assignment, Namespace: namespace, Checkout: root, Task: taskKey(task), Role: "worker", Template: "grok-4-7-high-worker", Expected: admission.Active, Claim: claim}
	if _, err = h.store.BeginAdmissionEffect(context.Background(), "work", id, task.Selection.ID, "rsv-owned", effect); err != nil {
		t.Fatal(err)
	}
	launcher.terminal = &terminalReadback{Address: "t7", Name: intent.Name, Host: "local", CoreID: "scripted-core", CoreGeneration: 1, TaskID: id, Attempt: intent.Ordinal, Live: true, Workspace: root, Argv: []string{"grok"}, Account: "scripted-account", Template: "grok-4-7-high-worker"}
	if wrongClaim {
		claim = "999"
	}
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(sharedReceiptJSON(id, assignment, root, namespace, admission.Active, claim))}}
	h.SetRoutes(routes)
	return h, protocol.Request{Space: "work", TaskID: id, Admission: "reconcile", Evidence: "live", Cwd: root, Coordination: namespace}, routes
}

func assertNoActiveMutation(t *testing.T, routes *scriptedRoutes) {
	t.Helper()
	for _, args := range routes.args {
		if len(args) > 0 && args[0] != "reservations" {
			t.Fatalf("active effect was repeated: %v", args)
		}
	}
}
func TestApprovedExplicitLiveReconcileConsumesOwnedActiveCommit(t *testing.T) {
	t.Parallel()
	h, req, routes := explicitActiveFixture(t, "commit", false)
	got, err := h.admitWorker(context.Background(), req, 1)
	if err != nil {
		t.Fatalf("owned active outcome was not consumed: %v", err)
	}
	if got.Selection.ReservationState != admission.Active || hasAdmissionEffects(got.Selection.AdmissionAttempt) {
		t.Fatal("matching commit remains unresolved")
	}
	assertNoActiveMutation(t, routes)
}
func TestApprovedExplicitLiveReconcileRejectsOtherClaim(t *testing.T) {
	t.Parallel()
	h, req, routes := explicitActiveFixture(t, "commit", true)
	if _, err := h.admitWorker(context.Background(), req, 1); err == nil {
		t.Fatal("a different dispatch claim was accepted")
	}
	got, err := h.store.InspectTask(context.Background(), "work", req.TaskID, 1)
	if err != nil || got.Selection == nil || !hasAdmissionEffects(got.Selection.AdmissionAttempt) {
		t.Fatal("the original commit operation was cleared")
	}
	assertNoActiveMutation(t, routes)
}
func TestApprovedGovernedActiveReceiptRemainsPendingWithoutCurrentPolicy(t *testing.T) {
	t.Parallel()
	h, req, routes := explicitActiveFixture(t, "commit", false)
	original := string(routes.envelopes[0].Output)
	routes.envelopes[0].Output = json.RawMessage(strings.Replace(original, `"state":`, `"policy_governed":true,"state":`, 1))
	if _, err := h.admitWorker(context.Background(), req, 1); err == nil {
		t.Fatal("governed active commit recovered without current policy qualification")
	}
	got, err := h.store.InspectTask(context.Background(), "work", req.TaskID, 1)
	if err != nil || got.Selection == nil || !hasAdmissionEffects(got.Selection.AdmissionAttempt) {
		t.Fatal("governed commit was cleared without current policy qualification")
	}
	assertNoActiveMutation(t, routes)
}

func TestApprovedActiveReceiptDoesNotResolveLiveReconcile(t *testing.T) {
	t.Parallel()
	h, req, routes := explicitActiveFixture(t, "reconcile", false)
	if _, err := h.admitWorker(context.Background(), req, 1); err == nil {
		t.Fatal("an active receipt resolved a live reconciliation of unknown outcome")
	}
	got, err := h.store.InspectTask(context.Background(), "work", req.TaskID, 1)
	if err != nil || got.Selection == nil || !hasAdmissionEffects(got.Selection.AdmissionAttempt) {
		t.Fatal("the live reconciliation operation was cleared")
	}
	assertNoActiveMutation(t, routes)
}
