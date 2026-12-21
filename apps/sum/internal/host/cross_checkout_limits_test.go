package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type crossCheckoutLimitFixture struct {
	repo           string
	binary         string
	dir            string
	nativeCheckout string
	hostCheckout   string
	namespace      string
	policy         string
	revision       string
	runtimeDir     string
	host           *Host
	task           store.WorkTask
	limits         json.RawMessage
}

func newCrossCheckoutLimitFixture(t *testing.T, templateCap, repositoryCap, poolCap int) crossCheckoutLimitFixture {
	t.Helper()
	repo, binary := realResolverRepo(t)
	dir, err := os.MkdirTemp("/tmp", "sum-cross-limits-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	nativeCheckout := filepath.Join(dir, "native-checkout")
	hostCheckout := filepath.Join(dir, "host-checkout")
	namespace := filepath.Join(dir, "coordination")
	for _, path := range []string{nativeCheckout, hostCheckout, namespace} {
		if err = os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, checkout := range []string{nativeCheckout, hostCheckout} {
		if out, err := exec.Command("git", "init", "-q", checkout).CombinedOutput(); err != nil {
			t.Fatalf("git init: %s %v", out, err)
		}
	}
	nativeCheckout, err = canonicalPath(nativeCheckout)
	if err != nil {
		t.Fatal(err)
	}
	hostCheckout, err = canonicalPath(hostCheckout)
	if err != nil {
		t.Fatal(err)
	}
	namespace, err = canonicalPath(namespace)
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "policy.json")
	body := []byte(fmt.Sprintf(`{"version":1,"templates":{"pin":{"max_concurrent":%d,"approved":{"executable":"/bin/true","permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}},"roles":{}}`, templateCap))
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
	task, err := h.store.CreateTask(ctx, "work", "create", "Cross-checkout limit contender", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	limits := json.RawMessage(fmt.Sprintf(`{"repository":"owner/repo","per_repository":%d,"pool":"pool-a","per_pool":%d,"template":%d}`, repositoryCap, poolCap, templateCap))
	attempt, err := json.Marshal(map[string]string{"host": "mock-host", "account": "mock-account", "role": "worker", "template": "pin", "project": "owner/repo"})
	if err != nil {
		t.Fatal(err)
	}
	launch := json.RawMessage(`{"harness":"grok","executable":"grok","command_argv":["grok"]}`)
	_, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: launch, AdmissionAttempt: string(attempt), HelperState: "completed", PolicyPath: policy, PolicyRevision: revision, TemplateRevision: "template", PoolKeys: json.RawMessage(`["pool-a"]`), Limits: limits, Text: "Qualified cross-checkout selection"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	fixture := crossCheckoutLimitFixture{repo: repo, binary: binary, dir: dir, nativeCheckout: nativeCheckout, hostCheckout: hostCheckout, namespace: namespace, policy: policy, revision: revision, runtimeDir: runtimeDir, host: h, task: task, limits: limits}
	t.Cleanup(func() { _ = h.Close() })
	return fixture
}

func runCrossCheckoutNative(t *testing.T, binary string, args ...string) map[string]any {
	t.Helper()
	out, err := exec.Command(binary, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("native sum-route %s: %s %v", strings.Join(args, " "), out, err)
	}
	var receipt map[string]any
	if json.Unmarshal(out, &receipt) != nil {
		t.Fatalf("native sum-route output is not a receipt: %s", out)
	}
	return receipt
}

func nativeActiveReceipt(t *testing.T, fixture crossCheckoutLimitFixture, repositoryCap, poolCap, templateCap int) string {
	t.Helper()
	reserveArgs := []string{"reserve", "--coordination-dir", fixture.namespace, "--policy", fixture.policy, "--task-id", "native-1", "--assignment-id", "native-1-selection", "--role", "worker", "--template", "pin", "--policy-revision", fixture.revision, "--template-revision", "template", "--checkout", fixture.nativeCheckout, "--repository", "owner/repo", "--repository-limit", strconv.Itoa(repositoryCap), "--pool-key", "pool-a", "--pool-limit", strconv.Itoa(poolCap), "--template-limit", strconv.Itoa(templateCap)}
	reserved := runCrossCheckoutNative(t, fixture.binary, reserveArgs...)
	receiptID, _ := reserved["reservation_id"].(string)
	if receiptID == "" || reserved["state"] != "reserved" {
		t.Fatalf("native reserve did not create a reserved receipt: %+v", reserved)
	}
	claim := "native-dispatch-1"
	claimed := runCrossCheckoutNative(t, fixture.binary, "reconcile", "--coordination-dir", fixture.namespace, "--reservation-id", receiptID, "--evidence", "uncertain", "--expect-assignment-id", "native-1-selection", "--expect-role", "worker", "--expect-template", "pin", "--expect-task-id", "native-1", "--expect-dispatch-id", claim)
	if claimed["state"] != admission.Uncertain || claimed["dispatch_claim"] != claim {
		t.Fatalf("native dispatch claim did not hold the receipt: %+v", claimed)
	}
	active := runCrossCheckoutNative(t, fixture.binary, "commit", "--coordination-dir", fixture.namespace, "--reservation-id", receiptID, "--policy", fixture.policy, "--policy-revision", fixture.revision, "--template-revision", "template", "--expect-dispatch-id", claim, "--repository-limit", strconv.Itoa(repositoryCap), "--pool-limit", strconv.Itoa(poolCap))
	if active["state"] != admission.Active || active["dispatch_claim"] != claim {
		t.Fatalf("native dispatch did not commit active: %+v", active)
	}
	return receiptID
}

func TestApprovedRealCrossCheckoutCapsAcrossNativeAndHostRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		templateCap   int
		repositoryCap int
		poolCap       int
		want          string
	}{
		{name: "template cap", templateCap: 1, repositoryCap: 2, poolCap: 2, want: "template occupancy is full"},
		{name: "repository cap", templateCap: 3, repositoryCap: 1, poolCap: 2, want: "repository-limit-full"},
		{name: "pool cap", templateCap: 3, repositoryCap: 2, poolCap: 1, want: "pool-limit-full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCrossCheckoutLimitFixture(t, tc.templateCap, tc.repositoryCap, tc.poolCap)
			receiptID := nativeActiveReceipt(t, fixture, tc.repositoryCap, tc.poolCap, tc.templateCap)
			if err := fixture.host.Close(); err != nil {
				t.Fatal(err)
			}
			h, err := Open(fixture.runtimeDir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Close() })
			h.SetHelper(fixture.repo, "", "")
			fixture.host = h
			ctx := context.Background()
			task, err := h.store.InspectTask(ctx, "work", fixture.task.ID, 1700000000000)
			if err != nil {
				t.Fatal(err)
			}
			req := protocol.Request{Space: "work", TaskID: task.ID, Cwd: fixture.hostCheckout, Coordination: fixture.namespace, Repo: "owner/repo"}
			err = h.reserveCheckout(ctx, req, &task, fixture.hostCheckout)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("cross-checkout cap refusal: %v want %q", err, tc.want)
			}
			seen, err := h.store.InspectTask(ctx, "work", task.ID, 1700000000000)
			if err != nil || seen.Selection == nil {
				t.Fatal(err)
			}
			if seen.Selection.ReservationID != "" || seen.Selection.ReservationState != "" || hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
				t.Fatalf("cross-checkout cap refusal wedged a mutation: %+v", seen.Selection)
			}
			out, err := exec.Command(fixture.binary, "reservations", "--coordination-dir", fixture.namespace).Output()
			if err != nil {
				t.Fatal(err)
			}
			var rows []struct {
				ID       string `json:"reservation_id"`
				State    string `json:"state"`
				Checkout string `json:"checkout"`
			}
			if json.Unmarshal(out, &rows) != nil || len(rows) != 1 || rows[0].ID != receiptID || rows[0].State != admission.Active || rows[0].Checkout != fixture.nativeCheckout {
				t.Fatalf("native active receipt changed after host refusal: %s", out)
			}
		})
	}
}

type countingCommitInvoker struct {
	delegate route.Invoker
	commits  int
}

func (c *countingCommitInvoker) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) > 0 && args[0] == "commit" {
		c.commits++
	}
	return c.delegate.Invoke(ctx, checkout, target, timeout, args)
}

func mutateCrossCheckoutReceipt(t *testing.T, namespace, receiptID string, mutate func(map[string]any)) {
	t.Helper()
	path := filepath.Join(namespace, "reservations", receiptID+".json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]any
	if json.Unmarshal(body, &receipt) != nil {
		t.Fatalf("receipt fixture is unreadable: %s", body)
	}
	mutate(receipt)
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func reserveCrossCheckoutReceipt(t *testing.T, fixture crossCheckoutLimitFixture, taskID, assignment, checkout string, repository, pool bool) string {
	t.Helper()
	args := []string{"reserve", "--coordination-dir", fixture.namespace, "--policy", fixture.policy, "--task-id", taskID, "--assignment-id", assignment, "--role", "worker", "--template", "pin", "--policy-revision", fixture.revision, "--template-revision", "template", "--template-limit", "3"}
	if checkout != "" {
		args = append(args, "--checkout", checkout)
	}
	if repository {
		args = append(args, "--repository", "owner/repo")
	}
	if pool {
		args = append(args, "--pool-key", "pool-a")
	}
	reserved := runCrossCheckoutNative(t, fixture.binary, args...)
	receiptID, _ := reserved["reservation_id"].(string)
	if receiptID == "" || reserved["state"] != admission.Reserved {
		t.Fatalf("adverse receipt reserve: %+v", reserved)
	}
	return receiptID
}

func claimCrossCheckoutReceipt(t *testing.T, fixture crossCheckoutLimitFixture, receiptID, taskID, assignment, claim string) {
	t.Helper()
	claimed := runCrossCheckoutNative(t, fixture.binary, "reconcile", "--coordination-dir", fixture.namespace, "--reservation-id", receiptID, "--evidence", "uncertain", "--expect-assignment-id", assignment, "--expect-role", "worker", "--expect-template", "pin", "--expect-task-id", taskID, "--expect-dispatch-id", claim)
	if claimed["state"] != admission.Uncertain || claimed["dispatch_claim"] != claim {
		t.Fatalf("adverse receipt claim: %+v", claimed)
	}
}

func TestApprovedRealCrossCheckoutMutationRefusesUnknownScope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		omitCheckout         bool
		omitRepository       bool
		omitPool             bool
		peerPool             bool
		persistPoolCap       bool
		persistRepositoryCap bool
		limits               string
		want                 string
	}{
		{name: "receipt has no pool keys", omitPool: true, peerPool: true, persistPoolCap: true, limits: `{"repository":"owner/repo","pool":"pool-a","per_pool":1}`, want: "pool scope is not verified"},
		{name: "repository scope is unknown", omitRepository: true, persistRepositoryCap: true, limits: `{"repository":"unknown","per_repository":1}`, want: "repository scope is not verified"},
		{name: "checkout scope is unknown", omitCheckout: true, limits: `{"repository":"owner/repo","per_checkout":1}`, want: "reserved receipt is not still reserved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newCrossCheckoutLimitFixture(t, 3, 2, 2)
			checkout := fixture.hostCheckout
			if tc.omitCheckout {
				checkout = ""
			}
			taskID := taskKey(fixture.task)
			assignment := assignmentKey(fixture.task)
			receiptID := reserveCrossCheckoutReceipt(t, fixture, taskID, assignment, checkout, !tc.omitRepository, !tc.omitPool)
			if tc.persistPoolCap || tc.persistRepositoryCap {
				mutateCrossCheckoutReceipt(t, fixture.namespace, receiptID, func(receipt map[string]any) {
					limits, _ := receipt["limits"].(map[string]any)
					if tc.persistPoolCap {
						limits["per_pool"] = 1
					}
					if tc.persistRepositoryCap {
						limits["per_repository"] = 1
					}
				})
			}
			if tc.peerPool {
				peerID := reserveCrossCheckoutReceipt(t, fixture, "native-peer", "native-peer-selection", fixture.nativeCheckout, true, true)
				if peerID == receiptID {
					t.Fatal("peer receipt reused the target receipt id")
				}
			}
			claim := "1"
			claimCrossCheckoutReceipt(t, fixture, receiptID, taskID, assignment, claim)
			attemptCheckout := fixture.hostCheckout
			attempt, err := json.Marshal(map[string]string{"operation": "reserve", "namespace": fixture.namespace, "checkout": attemptCheckout, "assignment": assignment, "role": "worker", "template": "pin", "task": taskID, "policy_path": fixture.policy, "policy_revision": fixture.revision, "template_revision": "template", "project": "owner/repo", "host": "mock-host"})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			selection := store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: json.RawMessage(`{"harness":"grok","executable":"grok","command_argv":["grok"]}`), AdmissionAttempt: string(attempt), HelperState: "completed", PolicyPath: fixture.policy, PolicyRevision: fixture.revision, TemplateRevision: "template", PoolKeys: json.RawMessage(`[]`), Limits: json.RawMessage(tc.limits), Coordination: fixture.namespace, ReservationID: receiptID, ReservationState: admission.Uncertain, Text: "Unknown scope selection"}
			if _, err = fixture.host.store.SaveSelection(ctx, "work", fixture.task.ID, selection); err != nil {
				t.Fatal(err)
			}
			task, err := fixture.host.store.InspectTask(ctx, "work", fixture.task.ID, 1700000000000)
			if err != nil {
				t.Fatal(err)
			}
			counter := &countingCommitInvoker{delegate: fixture.host.routesOf()}
			fixture.host.SetRoutes(counter)
			err = fixture.host.claimReserved(ctx, "work", task, fixture.hostCheckout, "", claim)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("unknown-scope mutation error: %v want %q", err, tc.want)
			}
			if counter.commits != 0 {
				t.Fatalf("unknown-scope mutation reached commit %d times", counter.commits)
			}
			out, err := exec.Command(fixture.binary, "reservations", "--coordination-dir", fixture.namespace, "--reservation-id", receiptID).Output()
			if err != nil {
				t.Fatal(err)
			}
			var rows []struct {
				ID    string `json:"reservation_id"`
				State string `json:"state"`
				Claim string `json:"dispatch_claim"`
			}
			if json.Unmarshal(out, &rows) != nil || len(rows) != 1 || rows[0].ID != receiptID || rows[0].State != admission.Uncertain || rows[0].Claim != claim {
				t.Fatalf("unknown-scope receipt changed: %s", out)
			}
			seen, err := fixture.host.store.InspectTask(ctx, "work", fixture.task.ID, 1700000000000)
			if err != nil || seen.Selection == nil {
				t.Fatal(err)
			}
			if seen.Selection.ReservationState == admission.Active || hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
				t.Fatalf("unknown-scope mutation was committed or wedged: %+v", seen.Selection)
			}
		})
	}
}
