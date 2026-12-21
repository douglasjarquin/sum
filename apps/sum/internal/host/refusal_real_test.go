package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type refusalFixture struct {
	repo      string
	binary    string
	dir       string
	namespace string
	policy    string
	revision  string
	host      *Host
}

func newRefusalFixture(t *testing.T) refusalFixture {
	t.Helper()
	repo, binary := realResolverRepo(t)
	dir, err := os.MkdirTemp("/tmp", "sum-refusal-real-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	namespace := filepath.Join(dir, "coord")
	if err = os.Mkdir(namespace, 0o700); err != nil {
		t.Fatal(err)
	}
	namespace, err = canonicalPath(namespace)
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "policy.json")
	body := []byte(`{"version":1,"templates":{"pin":{"max_concurrent":1,"approved":{"executable":"/bin/true","permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}},"roles":{}}`)
	if err = os.WriteFile(policy, body, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.SetHelper(repo, "", "")
	return refusalFixture{repo: repo, binary: binary, dir: dir, namespace: namespace, policy: policy, revision: fmt.Sprintf("sha256:%x", sha256.Sum256(body)), host: h}
}

func (fixture refusalFixture) checkout(t *testing.T, name string) string {
	t.Helper()
	checkout := filepath.Join(fixture.dir, name)
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", checkout).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	root, err := canonicalPath(checkout)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func (fixture refusalFixture) task(t *testing.T, title string) store.WorkTask {
	t.Helper()
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := fixture.host.store.CreateTask(ctx, "work", "create-"+title, title, "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(fixture.host.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fixture.host.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: json.RawMessage(`{"harness":"grok","executable":"grok","command_argv":["grok"]}`), HelperState: "completed", PolicyPath: fixture.policy, PolicyRevision: fixture.revision, TemplateRevision: "template", Text: "Qualified selection"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = fixture.host.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func assertReserveRefusedCleanly(t *testing.T, h *Host, task store.WorkTask, err error, diagnostic string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), diagnostic) {
		t.Fatalf("reserve did not return the qualified refusal %q: %v", diagnostic, err)
	}
	if strings.Contains(err.Error(), "uncertain") {
		t.Fatalf("pre-mutation refusal was misclassified as uncertain: %v", err)
	}
	seen, inspectErr := h.store.InspectTask(context.Background(), "work", task.ID, 1)
	if inspectErr != nil || seen.Selection == nil {
		t.Fatal(inspectErr)
	}
	if seen.Selection.ReservationID != "" || seen.Selection.ReservationState != "" || hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("pre-mutation refusal wedged the reserve operation: %+v", seen.Selection)
	}
}

func TestApprovedRealCrossRuntimeCheckoutWriterRefusalDoesNotWedgeReserve(t *testing.T) {
	t.Parallel()
	fixture := newRefusalFixture(t)
	checkout := fixture.checkout(t, "checkout")
	out, err := exec.Command(fixture.binary, "reserve", "--coordination-dir", fixture.namespace, "--policy", fixture.policy, "--task-id", "native", "--assignment-id", "native", "--role", "worker", "--template", "pin", "--policy-revision", fixture.revision, "--template-revision", "template", "--template-limit", "1", "--checkout", checkout).CombinedOutput()
	if err != nil {
		t.Fatalf("native reserve: %s %v", out, err)
	}
	task := fixture.task(t, "Cross-runtime contender")
	req := protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout, Coordination: fixture.namespace}
	err = fixture.host.reserveCheckout(context.Background(), req, &task, checkout)
	assertReserveRefusedCleanly(t, fixture.host, task, err, "checkout-writer-active")
	err = fixture.host.reserveCheckout(context.Background(), req, &task, checkout)
	assertReserveRefusedCleanly(t, fixture.host, task, err, "checkout-writer-active")
}

func TestApprovedRealTemplateCapacityRefusalDoesNotWedgeReserve(t *testing.T) {
	t.Parallel()
	fixture := newRefusalFixture(t)
	firstCheckout := fixture.checkout(t, "first-checkout")
	first := fixture.task(t, "First template occupant")
	req := protocol.Request{Space: "work", TaskID: first.ID, Cwd: firstCheckout, Coordination: fixture.namespace}
	if err := fixture.host.reserveCheckout(context.Background(), req, &first, firstCheckout); err != nil {
		t.Fatalf("first template reservation: %v", err)
	}
	secondCheckout := fixture.checkout(t, "second-checkout")
	second := fixture.task(t, "Second template contender")
	req = protocol.Request{Space: "work", TaskID: second.ID, Cwd: secondCheckout, Coordination: fixture.namespace}
	err := fixture.host.reserveCheckout(context.Background(), req, &second, secondCheckout)
	assertReserveRefusedCleanly(t, fixture.host, second, err, "template occupancy is full")
}

func TestApprovedRealEmptyAuthoritativeReadRetiresLostPreReceiptReserve(t *testing.T) {
	t.Parallel()
	fixture := newRefusalFixture(t)
	checkout := fixture.checkout(t, "checkout")
	task := fixture.task(t, "Lost pre-receipt reserve")
	assignment := uniqueAssignment(task)
	attempt, err := json.Marshal(map[string]string{"operation": "reserve", "namespace": fixture.namespace, "checkout": checkout, "assignment": assignment, "role": "worker", "template": "pin", "task": taskKey(task), "policy_path": fixture.policy, "policy_revision": fixture.revision, "template_revision": "template"})
	if err != nil {
		t.Fatal(err)
	}
	if err = fixture.host.store.NoteAdmissionAttempt(context.Background(), "work", task.ID, task.Selection.ID, "", admission.Uncertain, string(attempt), fixture.namespace); err != nil {
		t.Fatal(err)
	}
	effect := store.AdmissionEffect{Operation: "reserve", Assignment: assignment, Namespace: fixture.namespace, Checkout: checkout, Task: taskKey(task), Role: "worker", Template: "pin", PolicyRevision: fixture.revision, TemplateRevision: "template", Expected: admission.Reserved}
	if _, err = fixture.host.store.BeginAdmissionEffect(context.Background(), "work", task.ID, task.Selection.ID, "", effect); err != nil {
		t.Fatal(err)
	}
	task, err = fixture.host.store.InspectTask(context.Background(), "work", task.ID, 1)
	if err != nil || task.Selection == nil || !hasAdmissionEffects(task.Selection.AdmissionAttempt) {
		t.Fatalf("missing pending reserve effect: %+v %v", task.Selection, err)
	}
	if err = fixture.host.recoverReservation(context.Background(), "work", &task, fixture.namespace, checkout); err != nil {
		t.Fatalf("empty authoritative admission read did not retire the lost reserve: %v", err)
	}
	if task.Selection == nil || task.Selection.ReservationID != "" || task.Selection.ReservationState != "" || hasAdmissionEffects(task.Selection.AdmissionAttempt) {
		t.Fatalf("lost pre-receipt reserve remains wedged: %+v", task.Selection)
	}
}
