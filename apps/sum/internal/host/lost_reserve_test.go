package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type droppedReserveReply struct {
	delegate route.Invoker
	writes   int
	last     route.Envelope
}

func (d *droppedReserveReply) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) == 0 || args[0] != "reserve" {
		return d.delegate.Invoke(ctx, checkout, target, timeout, args)
	}
	d.writes++
	if d.writes != 1 {
		return route.Envelope{}, errors.New("reserve mutation repeated")
	}
	envelope, err := d.delegate.Invoke(ctx, checkout, target, timeout, args)
	d.last = envelope
	if err == nil && envelope.State == "completed" {
		return route.Envelope{}, errors.New("mock dropped the reserve reply after the ledger write")
	}
	return envelope, err
}

func TestApprovedLostReserveReplyRecoversOriginalOperation(t *testing.T) {
	t.Parallel()
	_, source, _, _ := runtime.Caller(0)
	repo := filepath.Clean(filepath.Join(filepath.Dir(source), "../../../.."))
	binary := filepath.Join(repo, "tools/route/target/release/sum-route")
	if _, err := os.Stat(binary); err != nil {
		t.Skip("qualified local resolver artifact is not built")
	}
	dir, err := os.MkdirTemp("/tmp", "sum-lost-reserve-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	checkout := filepath.Join(dir, "checkout")
	namespace := filepath.Join(dir, "coord")
	for _, p := range []string{checkout, namespace} {
		if err = os.Mkdir(p, 0700); err != nil {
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
	body := []byte(`{"version":1,"templates":{"pin":{"approved":{"executable":"/bin/true","permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}},"roles":{}}`)
	if err = os.WriteFile(policy, body, 0600); err != nil {
		t.Fatal(err)
	}
	revision := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	root := filepath.Join(dir, "runtime")
	h, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(repo, "", "")
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Lost reserve", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", PolicyPath: policy, PolicyRevision: revision, TemplateRevision: "template", HelperState: "completed", Text: "Qualified selection"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	dropped := &droppedReserveReply{delegate: route.DiscoverInvoker{Root: repo}}
	h.SetRoutes(dropped)
	req := protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout, Coordination: namespace}
	if err = h.reserveCheckout(ctx, req, &task, checkout); err == nil {
		t.Fatal("lost reserve reply was accepted")
	}
	if dropped.writes != 1 || dropped.last.State != "completed" {
		t.Fatalf("reserve did not reach a successful ledger write: %+v", dropped.last)
	}
	before, err := h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || before.Selection == nil || before.Selection.ReservationID != "" || !hasAdmissionEffects(before.Selection.AdmissionAttempt) {
		t.Fatalf("reserve was not journaled before receiving a receipt: %+v %v", before.Selection, err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(root)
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
	if err = h.recoverReservation(ctx, "work", &task, namespace, checkout); err != nil {
		ledger, readErr := exec.Command(binary, "reservations", "--coordination-dir", namespace).CombinedOutput()
		t.Fatalf("recover original reservation: %v; attempt=%s ledger=%s read=%v", err, task.Selection.AdmissionAttempt, ledger, readErr)
	}
	if task.Selection == nil || task.Selection.ReservationID == "" || task.Selection.ReservationState != "reserved" || hasAdmissionEffects(task.Selection.AdmissionAttempt) {
		t.Fatalf("exact reserve recovery left an operation unresolved: %+v", task.Selection)
	}
	if dropped.writes != 1 {
		t.Fatalf("reserve was replayed: %d", dropped.writes)
	}
	data, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", task.Selection.ReservationID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) != 1 || rows[0].ID != task.Selection.ReservationID || rows[0].State != "reserved" {
		t.Fatalf("wrong recovered receipt: %s", data)
	}
	t.Log("the original pre-receipt reserve operation was recovered after reopen without another reserve")
}
