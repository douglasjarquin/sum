package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type dropCommitReply struct {
	delegate route.Invoker
	writes   int
}

func (d *dropCommitReply) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) > 0 && args[0] == "commit" {
		d.writes++
		env, err := d.delegate.Invoke(ctx, checkout, target, timeout, args)
		if err == nil && env.State == "completed" {
			return route.Envelope{}, errors.New("lost commit reply")
		}
		return env, err
	}
	return d.delegate.Invoke(ctx, checkout, target, timeout, args)
}

func TestApprovedRealLostCommitRecoversAfterReopen(t *testing.T) {
	runRealLostCommitRecovery(t, false)
}

func TestApprovedPolicyFreeExplicitRecoveryUsesRealReceipt(t *testing.T) {
	runRealLostCommitRecovery(t, true)
}

func runRealLostCommitRecovery(t *testing.T, explicit bool) {
	t.Helper()
	repo, binary, dir, checkout, namespace, receiptID, _ := sharedNonstartFixture(t)
	ctx := context.Background()
	h, task, runtimeDir, now := sharedNonstartHost(t, ctx, repo, dir, checkout, namespace, receiptID, mockLaunchAuthority{})
	defer h.Close()
	task, err := h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout, OriginalHost: "mock-host", OriginalAccount: "mock-account", OriginalCoreID: "mock-core", OriginalCoreGeneration: 1, ReservationID: receiptID, TemplateVerified: true, VerifiedHarness: "grok", VerifiedCommand: "grok"})
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout, Coordination: namespace}
	claim := strconv.FormatInt(intent.ID, 10)
	if err = h.holdDispatchReceipt(ctx, req, task, checkout, claim); err != nil {
		t.Fatalf("claim: %v", err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	dropped := &dropCommitReply{delegate: route.DiscoverInvoker{Root: repo}}
	h.SetRoutes(dropped)
	if err = h.claimReserved(ctx, "work", task, checkout, "", claim); err == nil {
		t.Fatal("lost commit reply reported success")
	}
	if dropped.writes != 1 {
		t.Fatalf("commit count: %d", dropped.writes)
	}
	if explicit {
		if err = h.store.RecordLaunch(ctx, intent.ID, store.LaunchRecord{Kind: "ambiguous", Address: "t7"}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receiptID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(out, &rows) != nil || len(rows) != 1 || rows[0].ID != receiptID || rows[0].State != "active" || rows[0].Claim != claim {
		t.Fatalf("wrong receipt after lost reply: %s", out)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || task.Selection == nil || !hasAdmissionEffects(task.Selection.AdmissionAttempt) {
		t.Fatalf("missing commit journal: %v", err)
	}
	var before map[string]string
	if err = json.Unmarshal([]byte(task.Selection.AdmissionAttempt), &before); err != nil {
		t.Fatal(err)
	}
	commitKey := ""
	for key := range before {
		if strings.HasPrefix(key, "effect:") {
			if commitKey != "" {
				t.Fatal("multiple effects before seeding")
			}
			commitKey = key
		}
	}
	if commitKey == "" {
		t.Fatal("commit effect missing")
	}
	otherKey := ""
	if !explicit {
		otherKey = seedPriorAdmissionEffect(t, h, task.ID, task.Selection.ID, store.AdmissionEffect{Operation: "release", Reservation: receiptID, Assignment: "task-1-selection", Namespace: namespace, Checkout: checkout, Task: "task-1", Role: "worker", Template: "pin", PolicyRevision: "policy", TemplateRevision: "template", Expected: "released"})
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal([]byte(task.Selection.AdmissionAttempt), &before); err != nil || (!explicit && before[otherKey] == "") {
		t.Fatal("missing seeded effect")
	}
	if len(task.Intents) != 1 || task.Intents[0].ID != intent.ID {
		t.Fatal("original intent was not saved before reopening")
	}
	originalIntent := task.Intents[0]
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(repo, "", "")
	h.SetRoutes(dropped)
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if task.Selection == nil || len(task.Intents) != 1 || !reflect.DeepEqual(task.Intents[0], originalIntent) {
		t.Fatal("original launch intent did not survive reopening")
	}
	var reopened map[string]string
	if err = json.Unmarshal([]byte(task.Selection.AdmissionAttempt), &reopened); err != nil || reopened[commitKey] != before[commitKey] || reopened[otherKey] != before[otherKey] {
		t.Fatal("original operation records did not survive reopening")
	}
	recoveredIntent := task.Intents[0]
	if explicit {
		h.SetLauncher(&scriptedLauncher{t: t, terminal: &terminalReadback{Address: "t7", Name: recoveredIntent.Name, Host: "mock-host", CoreID: "mock-core", CoreGeneration: 1, TaskID: task.ID, Attempt: recoveredIntent.Ordinal, Live: true, Workspace: checkout, Argv: []string{"grok"}, Account: "mock-account", Template: "pin"}})
		explicitReq := req
		explicitReq.Admission = "reconcile"
		explicitReq.Evidence = "live"
		_, err = h.admitWorker(ctx, explicitReq, now)
	} else {
		err = h.requireHeldActive(ctx, req, task, &recoveredIntent, now)
	}
	if explicit && err != nil {
		t.Fatalf("policy-free active commit was not recovered: %v", err)
	}
	if !explicit && err == nil {
		t.Fatal("recovery ignored an unrelated pending operation")
	}
	seen, err := h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	var after map[string]string
	if err = json.Unmarshal([]byte(seen.Selection.AdmissionAttempt), &after); err != nil {
		t.Fatal(err)
	}
	if _, exists := after[commitKey]; exists {
		t.Fatal("matching commit was not retired")
	}
	if !explicit {
		if after[otherKey] != before[otherKey] {
			t.Fatal("unrelated operation changed during recovery")
		}
		if err = h.store.EndAdmissionEffect(ctx, "work", task.ID, task.Selection.ID, receiptID, otherKey); err != nil {
			t.Fatal(err)
		}
	}
	if err = h.requireHeldActive(ctx, req, task, &recoveredIntent, now); err != nil {
		t.Fatalf("recover active receipt after resolving the other operation: %v", err)
	}
	if dropped.writes != 1 {
		t.Fatalf("commit was replayed: %d", dropped.writes)
	}
	seen, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Selection.ReservationState != "active" || hasAdmissionEffects(seen.Selection.AdmissionAttempt) {
		t.Fatalf("commit remains pending: %s", fmt.Sprint(seen.Selection))
	}
	t.Log("a real resolver committed the original claim; after host reopen the active receipt retired its matching journal without replay")
}
