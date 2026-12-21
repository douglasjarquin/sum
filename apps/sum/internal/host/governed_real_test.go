package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type governedRealFixture struct {
	repo       string
	binary     string
	dir        string
	checkout   string
	namespace  string
	policy     string
	policyBody []byte
	revision   string
	host       *Host
	task       store.WorkTask
	intent     store.WorkIntent
	claim      string
	receiptID  string
	dropped    *dropCommitReply
	runtimeDir string
	now        int64
}

func realResolverRepo(t *testing.T) (string, string) {
	t.Helper()
	_, source, _, _ := runtime.Caller(0)
	repo := filepath.Clean(filepath.Join(filepath.Dir(source), "../../../.."))
	binary := filepath.Join(repo, "tools/route/target/release/sum-route")
	if _, err := os.Stat(binary); err != nil {
		t.Skip("qualified local resolver artifact is not built")
	}
	return repo, binary
}

func startGovernedCommitLoss(t *testing.T) governedRealFixture {
	t.Helper()
	repo, binary := realResolverRepo(t)
	dir, err := os.MkdirTemp("/tmp", "sum-governed-real-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	checkout := filepath.Join(dir, "checkout")
	namespace := filepath.Join(dir, "coord")
	for _, path := range []string{checkout, namespace} {
		if err = os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if out, e := exec.Command("git", "init", "-q", checkout).CombinedOutput(); e != nil {
		t.Fatalf("git init: %s %v", out, e)
	}
	checkout, err = canonicalPath(checkout)
	if err != nil {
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
	revision := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	runtimeDir := filepath.Join(dir, "runtime")
	h, err := Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetHelper(repo, "", "")
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Governed real admission", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: json.RawMessage(`{"harness":"grok","executable":"grok","command_argv":["grok"]}`), HelperState: "completed", PolicyPath: policy, PolicyRevision: revision, TemplateRevision: "template", Text: "Qualified governed selection"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout, Coordination: namespace}
	if err = h.reserveCheckout(ctx, req, &task, checkout); err != nil {
		t.Fatalf("governed reserve through the real resolver: %v", err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || task.Selection == nil || task.Selection.ReservationID == "" || task.Selection.ReservationState != admission.Reserved {
		t.Fatalf("governed reserve did not produce a reserved receipt: %+v %v", task.Selection, err)
	}
	intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout, OriginalHost: "mock-host", OriginalAccount: "mock-account", OriginalCoreID: "mock-core", OriginalCoreGeneration: 1, ReservationID: task.Selection.ReservationID, TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"})
	if err != nil {
		t.Fatal(err)
	}
	claim := strconv.FormatInt(intent.ID, 10)
	if err = h.holdDispatchReceipt(ctx, req, task, checkout, claim); err != nil {
		t.Fatalf("claim governed receipt: %v", err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	dropped := &dropCommitReply{delegate: route.DiscoverInvoker{Root: repo}}
	h.SetRoutes(dropped)
	if err = h.claimReserved(ctx, "work", task, checkout, "", claim); err == nil {
		t.Fatal("lost governed commit reply reported success")
	}
	if dropped.writes != 1 {
		t.Fatalf("governed commit count: %d", dropped.writes)
	}
	receiptID := task.Selection.ReservationID
	out, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receiptID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID       string `json:"reservation_id"`
		State    string `json:"state"`
		Claim    string `json:"dispatch_claim"`
		Governed bool   `json:"policy_governed"`
		Source   string `json:"policy_source"`
	}
	if json.Unmarshal(out, &rows) != nil || len(rows) != 1 || rows[0].ID != receiptID || rows[0].State != admission.Active || rows[0].Claim != claim || !rows[0].Governed || rows[0].Source == "" {
		t.Fatalf("wrong governed receipt after lost reply: %s", out)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetHelper(repo, "", "")
	h.SetRoutes(dropped)
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(task.Intents) != 1 || task.Selection == nil || !hasAdmissionEffects(task.Selection.AdmissionAttempt) {
		t.Fatalf("governed commit journal did not survive reopen: %+v %v", task.Selection, err)
	}
	fixture := governedRealFixture{repo: repo, binary: binary, dir: dir, checkout: checkout, namespace: namespace, policy: policy, policyBody: body, revision: revision, host: h, task: task, intent: task.Intents[0], claim: claim, receiptID: receiptID, dropped: dropped, runtimeDir: runtimeDir, now: now}
	t.Cleanup(func() { _ = h.Close() })
	return fixture
}

func TestApprovedGovernedRealReserveCommitAndHeldActiveRecover(t *testing.T) {
	t.Parallel()
	fixture := startGovernedCommitLoss(t)
	h := fixture.host
	req := protocol.Request{Space: "work", TaskID: fixture.task.ID, Cwd: fixture.checkout, Coordination: fixture.namespace}
	if err := h.requireHeldActive(context.Background(), req, fixture.task, &fixture.intent, fixture.now); err != nil {
		t.Fatalf("current governed policy did not qualify the active receipt: %v", err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", fixture.task.ID, fixture.now)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Selection.ReservationState != admission.Active || hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("governed commit remains pending: %+v", seen.Selection)
	}
	if fixture.dropped.writes != 1 {
		t.Fatalf("governed commit was replayed: %d", fixture.dropped.writes)
	}
}

func TestApprovedGovernedRealExplicitLiveReconcileRecovers(t *testing.T) {
	t.Parallel()
	fixture := startGovernedCommitLoss(t)
	h := fixture.host
	if err := h.store.RecordLaunch(context.Background(), fixture.intent.ID, store.LaunchRecord{Kind: "ambiguous", Address: "t7"}); err != nil {
		t.Fatal(err)
	}
	h.SetLauncher(&scriptedLauncher{t: t, terminal: &terminalReadback{Address: "t7", Name: fixture.intent.Name, Host: "mock-host", CoreID: "mock-core", CoreGeneration: 1, TaskID: fixture.task.ID, Attempt: fixture.intent.Ordinal, Live: true, Workspace: fixture.checkout, Argv: []string{"grok"}, Account: "mock-account", Template: "pin"}})
	req := protocol.Request{Space: "work", TaskID: fixture.task.ID, Admission: "reconcile", Evidence: "live", Cwd: fixture.checkout, Coordination: fixture.namespace}
	if _, err := h.admitWorker(context.Background(), req, fixture.now); err != nil {
		t.Fatalf("explicit live reconcile did not qualify the governed active receipt: %v", err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", fixture.task.ID, fixture.now)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Selection.ReservationState != admission.Active || hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("governed explicit reconcile remains pending: %+v", seen.Selection)
	}
	if fixture.dropped.writes != 1 {
		t.Fatalf("governed commit was replayed: %d", fixture.dropped.writes)
	}
}

func TestApprovedGovernedRealPolicyDriftKeepsCommitPending(t *testing.T) {
	t.Parallel()
	fixture := startGovernedCommitLoss(t)
	drifted := []byte(`{"version":1,"templates":{"pin":{"max_concurrent":2,"approved":{"executable":"/bin/true","permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}},"roles":{}}`)
	if err := os.WriteFile(fixture.policy, drifted, 0o600); err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Space: "work", TaskID: fixture.task.ID, Cwd: fixture.checkout, Coordination: fixture.namespace}
	err := fixture.host.requireHeldActive(context.Background(), req, fixture.task, &fixture.intent, fixture.now)
	if err == nil || !strings.Contains(err.Error(), "policy-revision-mismatch") {
		t.Fatalf("policy drift did not fail closed: %v", err)
	}
	seen, err := fixture.host.store.InspectTask(context.Background(), "work", fixture.task.ID, fixture.now)
	if err != nil || seen.Selection == nil || !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("policy drift cleared the governed commit: %+v %v", seen.Selection, err)
	}
}

func TestApprovedGovernedRealTemplateCapacityDriftKeepsCommitPending(t *testing.T) {
	t.Parallel()
	fixture := startGovernedCommitLoss(t)
	otherCheckout := filepath.Join(fixture.dir, "other-checkout")
	if err := os.Mkdir(otherCheckout, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", otherCheckout).CombinedOutput(); err != nil {
		t.Fatalf("git init other: %s %v", out, err)
	}
	out, err := exec.Command(fixture.binary, "reserve", "--coordination-dir", fixture.namespace, "--task-id", "other", "--assignment-id", "other", "--role", "worker", "--template", "pin", "--policy-revision", "policy", "--template-revision", "template", "--checkout", otherCheckout).CombinedOutput()
	if err != nil {
		t.Fatalf("other template reservation: %s %v", out, err)
	}
	req := protocol.Request{Space: "work", TaskID: fixture.task.ID, Cwd: fixture.checkout, Coordination: fixture.namespace}
	err = fixture.host.requireHeldActive(context.Background(), req, fixture.task, &fixture.intent, fixture.now)
	if err == nil || !strings.Contains(err.Error(), "template occupancy is full") {
		t.Fatalf("template capacity drift did not fail closed: %v", err)
	}
	seen, inspectErr := fixture.host.store.InspectTask(context.Background(), "work", fixture.task.ID, fixture.now)
	if inspectErr != nil || seen.Selection == nil || !hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("template capacity drift cleared the governed commit: %+v %v", seen.Selection, inspectErr)
	}
}
