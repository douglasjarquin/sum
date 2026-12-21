package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func fixedRealSelectionFixture(t *testing.T, governed bool) (*Host, store.WorkTask, protocol.Request, string, string, string, string) {
	t.Helper()
	repo, binary := realResolverRepo(t)
	dir, err := os.MkdirTemp("/tmp", "sum-fixed-real-")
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
	policy := ""
	revision := ""
	if governed {
		policy = filepath.Join(dir, "policy.json")
		body := []byte(`{"version":1,"templates":{"pin":{"approved":{"executable":"/bin/true","permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}},"roles":{}}`)
		if err = os.WriteFile(policy, body, 0o600); err != nil {
			t.Fatal(err)
		}
		revision = fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	}
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	h.SetHelper(repo, "", "")
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Fixed command admission", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	launch := json.RawMessage(`{"launch_digest":"sha256:1111111111111111111111111111111111111111111111111111111111111111","executable":"worker-bin","command_argv":["worker-bin","--serve"]}`)
	selectionRevision := revision
	if governed {
		selectionRevision = "stale-selection-revision"
	}
	_, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Harness: "grok", Launch: launch, HelperState: "completed", PolicyPath: policy, PolicyRevision: selectionRevision, PoolKeys: []byte(`["pool-a"]`), Limits: []byte(`{"total":2,"repository":"owner/repo","per_repository":2,"pool":"pool-a","per_pool":2,"per_checkout":1,"template":1}`), Text: "Fixed command selection"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout, Coordination: namespace}
	return h, task, req, checkout, namespace, revision, binary
}

func runFixedRealReservation(t *testing.T, governed bool) {
	t.Helper()
	h, task, req, checkout, namespace, revision, binary := fixedRealSelectionFixture(t, governed)
	if err := h.reserveFixedCommand(context.Background(), req, &task, namespace, checkout, "fixed-assignment"); err != nil {
		t.Fatalf("fixed-command reserve through the real resolver: %v", err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task.ID, 1)
	if err != nil || seen.Selection == nil || seen.Selection.ReservationID == "" || seen.Selection.ReservationState != admission.Reserved || hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("fixed-command reserve did not retire cleanly: %+v %v", seen.Selection, err)
	}
	out, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", seen.Selection.ReservationID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID               string   `json:"reservation_id"`
		State            string   `json:"state"`
		Template         string   `json:"template"`
		PolicyRevision   string   `json:"policy_revision"`
		TemplateRevision string   `json:"template_revision"`
		FixedCommand     bool     `json:"fixed_command"`
		Governed         bool     `json:"policy_governed"`
		Repository       string   `json:"repository"`
		PoolKeys         []string `json:"pool_keys"`
		Limits           struct {
			Total         *int `json:"total"`
			PerRepository *int `json:"per_repository"`
			PerPool       *int `json:"per_pool"`
			PerCheckout   *int `json:"per_checkout"`
		} `json:"limits"`
		TemplateLimit *int `json:"template_limit"`
	}
	if json.Unmarshal(out, &rows) != nil || len(rows) != 1 {
		t.Fatalf("fixed-command receipt unreadable: %s", out)
	}
	row := rows[0]
	if row.ID != seen.Selection.ReservationID || row.State != admission.Reserved || row.Template != "" || !row.FixedCommand || row.TemplateRevision != "sha256:1111111111111111111111111111111111111111111111111111111111111111" {
		t.Fatalf("wrong fixed-command receipt identity: %s", out)
	}
	if row.Repository != "owner/repo" || len(row.PoolKeys) != 1 || row.PoolKeys[0] != "pool-a" || row.Limits.Total == nil || *row.Limits.Total != 2 || row.Limits.PerRepository == nil || *row.Limits.PerRepository != 2 || row.Limits.PerPool == nil || *row.Limits.PerPool != 2 || row.Limits.PerCheckout == nil || *row.Limits.PerCheckout != 1 || row.TemplateLimit != nil {
		t.Fatalf("fixed-command receipt scope and limits: %s", out)
	}
	if governed {
		if !row.Governed || row.PolicyRevision != revision {
			t.Fatalf("fixed-command governed reserve did not use the current policy digest: %s", out)
		}
	} else if row.Governed || row.PolicyRevision != row.TemplateRevision {
		t.Fatalf("fixed-command policy-free reserve identity drifted: %s", out)
	}
}

func TestApprovedPolicyFreeFixedCommandReserveUsesRealResolver(t *testing.T) {
	t.Parallel()
	runFixedRealReservation(t, false)
}

func TestApprovedGovernedFixedCommandReserveUsesCurrentPolicyDigest(t *testing.T) {
	t.Parallel()
	runFixedRealReservation(t, true)
}
