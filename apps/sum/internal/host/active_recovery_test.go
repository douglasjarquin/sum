package host

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedLostCommitRecoversFromOwnedActiveReceipt(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	id := startSelectionTask(t, call, "lost-commit")
	checkout, namespace := t.TempDir(), t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, id, checkout, namespace, root, admission.Active, "lost commit")
	intent := beginQualifiedOwnedLaunch(t, h, id, root)
	task, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	effect := store.AdmissionEffect{Operation: "commit", Reservation: "rsv-owned", Assignment: assignment, Namespace: namespace, Checkout: root, Task: taskKey(task), Role: "worker", Template: "grok-4-7-high-worker", Expected: admission.Active, Claim: claim}
	if _, err = h.store.BeginAdmissionEffect(context.Background(), "work", id, task.Selection.ID, "rsv-owned", effect); err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	active := sharedReceiptJSON(id, assignment, root, namespace, admission.Active, claim)
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(active)}}
	h.SetRoutes(routes)
	if err = h.requireHeldActive(context.Background(), protocol.Request{Space: "work", TaskID: id}, task, &intent, 1); err != nil {
		t.Fatalf("matching active receipt did not recover: %v", err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Selection.ReservationState != admission.Active || hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("commit effect remains unresolved: %+v", seen.Selection)
	}
	for _, args := range routes.args {
		if len(args) > 0 && args[0] != "reservations" {
			t.Fatalf("recovery repeated a mutation: %v", args)
		}
	}
}

func TestApprovedActiveReceiptDoesNotClearOtherPendingOperation(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	id := startSelectionTask(t, call, "lost-commit")
	checkout, namespace := t.TempDir(), t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, id, checkout, namespace, root, admission.Active, "lost commit")
	intent := beginQualifiedOwnedLaunch(t, h, id, root)
	task, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	effect := store.AdmissionEffect{Operation: "commit", Reservation: "rsv-owned", Assignment: assignment, Namespace: namespace, Checkout: root, Task: taskKey(task), Role: "worker", Template: "grok-4-7-high-worker", Expected: admission.Active, Claim: claim}
	commitKey, err := h.store.BeginAdmissionEffect(context.Background(), "work", id, task.Selection.ID, "rsv-owned", effect)
	if err != nil {
		t.Fatal(err)
	}
	other := effect
	other.Operation = "reconcile"
	other.Expected = admission.Failed
	otherKey := seedPriorAdmissionEffect(t, h, id, task.Selection.ID, other)
	task, err = h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	var before map[string]string
	if err = json.Unmarshal([]byte(task.Selection.AdmissionAttempt), &before); err != nil || before[commitKey] == "" || before[otherKey] == "" {
		t.Fatal("both original operation records must exist before recovery")
	}
	active := sharedReceiptJSON(id, assignment, root, namespace, admission.Active, claim)
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(active)}}
	h.SetRoutes(routes)
	if err = h.requireHeldActive(context.Background(), protocol.Request{Space: "work", TaskID: id}, task, &intent, 1); err == nil {
		t.Fatal("another pending operation did not block active recovery")
	}
	seen, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	var after map[string]string
	if err = json.Unmarshal([]byte(seen.Selection.AdmissionAttempt), &after); err != nil {
		t.Fatal(err)
	}
	if _, exists := after[commitKey]; exists {
		t.Fatal("the matched commit was not retired")
	}
	if after[otherKey] != before[otherKey] {
		t.Fatal("recovery changed or cleared the other operation")
	}

	for _, args := range routes.args {
		if len(args) > 0 && args[0] != "reservations" {
			t.Fatalf("recovery repeated a mutation: %v", args)
		}
	}
}

func TestApprovedHeldActiveDoesNotResolveLiveReconcile(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	id := startSelectionTask(t, call, "lost-commit")
	checkout, namespace := t.TempDir(), t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, id, checkout, namespace, root, admission.Active, "lost commit")
	intent := beginQualifiedOwnedLaunch(t, h, id, root)
	task, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	effect := store.AdmissionEffect{Operation: "reconcile", Reservation: "rsv-owned", Assignment: assignment, Namespace: namespace, Checkout: root, Task: taskKey(task), Role: "worker", Template: "grok-4-7-high-worker", Expected: admission.Active, Claim: claim}
	if _, err = h.store.BeginAdmissionEffect(context.Background(), "work", id, task.Selection.ID, "rsv-owned", effect); err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	active := sharedReceiptJSON(id, assignment, root, namespace, admission.Active, claim)
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(active)}}
	h.SetRoutes(routes)
	if err = h.requireHeldActive(context.Background(), protocol.Request{Space: "work", TaskID: id}, task, &intent, 1); err == nil {
		t.Fatal("an existing active receipt resolved an uncertain live reconciliation")
	}
	seen, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatal("uncertain live reconciliation was cleared")
	}
	for _, args := range routes.args {
		if len(args) > 0 && args[0] != "reservations" {
			t.Fatalf("recovery repeated a mutation: %v", args)
		}
	}
}

func TestApprovedHeldActiveKeepsGovernedCommitPending(t *testing.T) {
	t.Parallel()
	h, _, call, _ := serveSelection(t)
	defer h.Close()
	id := startSelectionTask(t, call, "lost-commit")
	checkout, namespace := t.TempDir(), t.TempDir()
	root, err := comparableCheckout(checkout)
	if err != nil {
		t.Fatal(err)
	}
	assignment := saveOwnedSelection(t, h, id, checkout, namespace, root, admission.Active, "lost commit")
	intent := beginQualifiedOwnedLaunch(t, h, id, root)
	task, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	effect := store.AdmissionEffect{Operation: "commit", Reservation: "rsv-owned", Assignment: assignment, Namespace: namespace, Checkout: root, Task: taskKey(task), Role: "worker", Template: "grok-4-7-high-worker", Expected: admission.Active, Claim: claim}
	if _, err = h.store.BeginAdmissionEffect(context.Background(), "work", id, task.Selection.ID, "rsv-owned", effect); err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	active := strings.Replace(sharedReceiptJSON(id, assignment, root, namespace, admission.Active, claim), `"state":`, `"policy_governed":true,"state":`, 1)
	routes := &scriptedRoutes{envelopes: []route.Envelope{completedEnvelope(active)}}
	h.SetRoutes(routes)
	if err = h.requireHeldActive(context.Background(), protocol.Request{Space: "work", TaskID: id}, task, &intent, 1); err == nil {
		t.Fatal("a governed active receipt was recovered without current policy")
	}
	seen, err := h.store.InspectTask(context.Background(), "work", id, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatal("governed commit was cleared without current policy")
	}
	for _, args := range routes.args {
		if len(args) > 0 && args[0] != "reservations" {
			t.Fatalf("recovery repeated a mutation: %v", args)
		}
	}
}
