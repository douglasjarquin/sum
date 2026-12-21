package host

import (
	"context"
	"encoding/json"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type wrongCommitStateReply struct {
	delegate route.Invoker
	writes   int
}

func (w *wrongCommitStateReply) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) == 0 || args[0] != "commit" {
		return w.delegate.Invoke(ctx, checkout, target, timeout, args)
	}
	w.writes++
	envelope, err := w.delegate.Invoke(ctx, checkout, target, timeout, args)
	if err != nil || envelope.State != "completed" {
		return envelope, err
	}
	var receipt map[string]any
	if json.Unmarshal(envelope.Output, &receipt) != nil {
		return envelope, err
	}
	receipt["state"] = "reserved"
	encoded, marshalErr := json.Marshal(receipt)
	if marshalErr != nil {
		return envelope, marshalErr
	}
	envelope.Output = encoded
	return envelope, nil
}

func TestApprovedRealReturnedCommitStateDiffersAndFailsClosed(t *testing.T) {
	repo, binary, dir, checkout, namespace, receiptID, listener := sharedNonstartFixture(t)
	_ = listener.Close()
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
		t.Fatalf("claim governed receipt: %v", err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	wrong := &wrongCommitStateReply{delegate: route.DiscoverInvoker{Root: repo}}
	h.SetRoutes(wrong)
	if err = h.claimReserved(ctx, "work", task, checkout, "", claim); err == nil || !strings.Contains(err.Error(), "uncertain") {
		t.Fatalf("differing returned commit state error: %v", err)
	}
	if wrong.writes != 1 {
		t.Fatalf("commit count after differing state: %d", wrong.writes)
	}
	seen, err := h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || seen.Selection == nil || !hasAdmissionEffects(seen.Selection.AdmissionAttempt) || seen.Selection.ReservationState == "active" {
		t.Fatalf("differing returned state was trusted or cleared the journal: %+v %v", seen.Selection, err)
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
		t.Fatalf("real receipt after differing returned state: %s", out)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	reopened, err := h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || reopened.Selection == nil || !hasAdmissionEffects(reopened.Selection.AdmissionAttempt) {
		t.Fatalf("differing-state journal did not survive reopen: %+v %v", reopened.Selection, err)
	}
}

func TestApprovedRealEmptyTerminalListDoesNotSettleNonstart(t *testing.T) {
	t.Parallel()
	fixture := startGovernedCommitLoss(t)
	h := fixture.host
	if err := h.store.RecordLaunch(context.Background(), fixture.intent.ID, store.LaunchRecord{Kind: "ambiguous"}); err != nil {
		t.Fatal(err)
	}
	h.SetLauncher(&scriptedLauncher{t: t, dir: fixture.runtimeDir, listOK: true})
	req := protocol.Request{Space: "work", TaskID: fixture.task.ID, Cwd: fixture.checkout, Coordination: fixture.namespace}
	if _, err := h.reconcileWorker(context.Background(), req, fixture.now); err != nil {
		t.Fatalf("empty terminal list reconcile: %v", err)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", fixture.task.ID, fixture.now)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State == "nonstart" || seen.Intents[0].Outcome == "nonstart" || seen.Intents[0].Outcome != "list-empty" {
		t.Fatalf("empty terminal list was treated as nonstart or lost: %+v", seen.Intents)
	}
	if seen.Selection == nil || seen.Selection.ReservationState != admission.Uncertain {
		t.Fatalf("empty terminal list did not leave the active receipt uncertain: %+v", seen.Selection)
	}
	out, err := exec.Command(fixture.binary, "reservations", "--coordination-dir", fixture.namespace, "--reservation-id", fixture.receiptID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(out, &rows) != nil || len(rows) != 1 || rows[0].ID != fixture.receiptID || rows[0].State != admission.Active || rows[0].Claim != fixture.claim {
		t.Fatalf("empty terminal list changed the active receipt: %s", out)
	}
}
