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
	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestRealHCGovernedDispatchReadbackCommitAndSettlementSmoke(t *testing.T) {
	binDir, err := os.MkdirTemp("/tmp", "sum-hcbin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(binDir) })
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	fixture := startIsolatedHC(t)
	repo, _ := realResolverRepo(t)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "work-account")
	dir := fixture.root
	checkout := filepath.Join(dir, "governed-checkout")
	namespace := filepath.Join(dir, "governed-coordination")
	for _, path := range []string{checkout, namespace} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "init", "-q", checkout).CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	checkout, err = canonicalPath(checkout)
	if err != nil {
		t.Fatal(err)
	}
	namespace, err = canonicalPath(namespace)
	if err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(binDir, "grok")
	if err = exectest.WriteFile(worker, []byte("#!/bin/sh\nprintf '\\033]7501;state=idle\\007'\ntrap 'exit 0' INT\nwhile :; do sleep 1; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	templateDir := filepath.Join(fixture.root, "config", "herdr-core", "templates")
	if err = os.MkdirAll(templateDir, 0700); err != nil {
		t.Fatal(err)
	}
	templateScalar := worker + " --template-probe"
	templateBody := "---\nname: pin\ndescription: isolated real HC template fixture\ncommand: " + templateScalar + "\nsubmit: enter\n---\nReal HC template body.\n"
	if err = os.WriteFile(filepath.Join(templateDir, "pin.md"), []byte(templateBody), 0600); err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(dir, "governed-policy.json")
	body := []byte(`{"version":1,"templates":{"pin":{"max_concurrent":1,"approved":{"executable":"` + worker + `","permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}},"roles":{}}`)
	if err = os.WriteFile(policy, body, 0600); err != nil {
		t.Fatal(err)
	}
	revision := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	h, err := Open(filepath.Join(dir, "sum-runtime-governed"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(repo, "", "")
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Real HC governed dispatch", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	argv := []string{worker, "--template-probe"}
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := json.Marshal(map[string]string{"host": machine, "account": "work-account"})
	if err != nil {
		t.Fatal(err)
	}
	launch, err := json.Marshal(map[string]any{"harness": "grok", "executable": worker, "command_argv": argv, "host": machine})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: launch, AdmissionAttempt: string(attempt), HelperState: "completed", PolicyPath: policy, PolicyRevision: revision, TemplateRevision: "template", Text: "Qualified governed real-HC selection"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout, Coordination: namespace}
	if err = h.reserveCheckout(ctx, req, &task, checkout); err != nil {
		t.Fatalf("real governed reserve before real HC launch: %v", err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || task.Selection == nil || task.Selection.ReservationID == "" || task.Selection.ReservationState != admission.Reserved {
		t.Fatalf("real governed reserve state: %+v %v", task.Selection, err)
	}
	receiptID := task.Selection.ReservationID
	req.Profile = "pin"
	req.Harness = "grok"
	req.Argv = argv
	req.AccountEvidence = []string{"work-account"}
	req.Parentage = "no_parent"
	task, err = h.launchWorker(ctx, req, now, "")
	if err != nil {
		listed, _ := exec.Command("hc", "ls", "--all", "--json").CombinedOutput()
		got, _ := exec.Command("hc", "get", "--json", "--", "t1").CombinedOutput()
		t.Fatalf("real HC governed launch: %v; hc ls %s; hc get %s", err, listed, got)
	}
	if task.Writer == nil || !task.Writer.Claimed || task.Writer.Address == "" || len(task.Intents) != 1 {
		t.Fatalf("real HC governed writer was not published: %+v", task)
	}
	intent := task.Intents[0]
	address := task.Writer.Address
	*fixture.terminal = address
	if intent.OriginalCoreID != fixture.coreID || intent.OriginalCoreGeneration != 1 || intent.OriginalHost != machine || intent.OriginalAccount != "work-account" || intent.ReservationID != receiptID {
		t.Fatalf("real HC governed original binding: %+v", intent)
	}
	if task.Selection == nil || task.Selection.ReservationState != admission.Active {
		t.Fatalf("real HC governed reservation was not committed active: %+v", task.Selection)
	}
	observed, err := h.readbackForIntent(ctx, intent, address)
	if err != nil {
		t.Fatal(err)
	}
	canonicalCheckout, err := canonicalPath(checkout)
	if err != nil {
		t.Fatal(err)
	}
	if observed.CoreID != fixture.coreID || observed.CoreGeneration != 1 || observed.Address != address || observed.Name != intent.Name || observed.TaskID != task.ID || observed.Attempt != intent.Ordinal || !observed.Live || observed.Finished || observed.Workspace != canonicalCheckout || observed.Template != "pin" {
		t.Fatalf("real HC governed verified readback: %+v", observed)
	}
	if !argvReadbackMatches(argv, observed.Argv, true, templateScalar) {
		t.Fatalf("real HC governed template argv readback: expected %+v observed %+v scalar %q", argv, observed.Argv, templateScalar)
	}
	h.settleLaunchReservation(ctx, req, task, &intent, "finished")
	owner, err := h.store.SelectionByReservation(ctx, task.ID, receiptID)
	if err != nil || owner == nil || owner.ReservationState != admission.Settled {
		t.Fatalf("real HC governed settlement owner: %+v error %v", owner, err)
	}
	receipts, _, err := h.reservationView(ctx, policy, namespace, checkout, receiptID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 1 || receipts[0].ID != receiptID || receipts[0].State != admission.Settled || !claimOwned(receipts[0], intent.ID) {
		t.Fatalf("real HC governed settled receipt: %+v", receipts)
	}
}
