package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type droppedSettlementReply struct {
	delegate route.Invoker
	cancel   context.CancelFunc
	writes   int
}

func (d *droppedSettlementReply) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) > 0 && args[0] == "reconcile" && containsArg(args, "settled") {
		d.writes++
		if d.writes > 1 {
			return route.Envelope{}, errors.New("settlement mutation repeated")
		}
		envelope, err := d.delegate.Invoke(ctx, checkout, target, timeout, args)
		if err == nil && envelope.State == "completed" {
			d.cancel()
			return route.Envelope{}, errors.New("mock lost the resolver reply after the ledger write")
		}
		return envelope, err
	}
	return d.delegate.Invoke(ctx, checkout, target, timeout, args)
}

func TestApprovedLostRunKeepsSharedClaimAcrossReopen(t *testing.T) {
	_, source, _, _ := runtime.Caller(0)
	repo := filepath.Clean(filepath.Join(filepath.Dir(source), "../../../.."))
	binary := filepath.Join(repo, "tools/route/target/release/sum-route")
	if _, err := os.Stat(binary); err != nil {
		t.Skip("qualified local resolver artifact is not built")
	}
	dir, err := os.MkdirTemp("/tmp", "sum-shared-host-")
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
	reserve := func(task, assignment string) ([]byte, error) {
		return exec.Command(binary, "reserve", "--coordination-dir", namespace, "--task-id", task, "--assignment-id", assignment, "--role", "worker", "--template", "pin", "--policy-revision", "policy", "--template-revision", "template", "--checkout", checkout).CombinedOutput()
	}
	out, err := reserve("task-1", "task-1-selection")
	if err != nil {
		t.Fatalf("reserve: %s %v", out, err)
	}
	var receipt struct {
		ID string `json:"reservation_id"`
	}
	if json.Unmarshal(out, &receipt) != nil || receipt.ID == "" {
		t.Fatalf("reserve response %s", out)
	}
	socket := filepath.Join(dir, "core.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("HC_SOCKET", socket)
	runs := make(chan string, 2)
	var observationMu sync.Mutex
	var observation map[string]any
	go func() {
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer c.Close()
				dec := json.NewDecoder(c)
				enc := json.NewEncoder(c)
				var req struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				if dec.Decode(&req) != nil {
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run", "terminal.get"}}})
				if dec.Decode(&req) == nil {
					if req.Method == "terminal.get" {
						observationMu.Lock()
						defer observationMu.Unlock()
						if observation != nil {
							_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": observation})
						}
						return
					}
					if req.Method != "terminal.run" {
						runs <- req.Method
						return
					}
					data, readErr := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
					var rows []struct {
						ID    string `json:"reservation_id"`
						State string `json:"state"`
						Claim string `json:"dispatch_claim"`
					}
					if readErr != nil || json.Unmarshal(data, &rows) != nil || len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].State != "uncertain" || rows[0].Claim != "1" {
						runs <- "Run arrived before the matching shared claim"
						return
					}
					runs <- req.Method
				}
			}()
		}
	}()
	runtimeDir := filepath.Join(dir, "runtime")
	h, err := Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetHelper(repo, "", "")
	h.launchAuthority = mockLaunchAuthority{}
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Shared lost reply", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	attempt, _ := json.Marshal(map[string]string{"checkout": checkout, "namespace": namespace, "host": "mock-host", "role": "worker", "template": "pin", "assignment": "task-1-selection", "policy_revision": "policy", "template_revision": "template"})
	_, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: json.RawMessage(`{"harness":"grok","executable":"grok","command_argv":["grok"]}`), HelperState: "completed", Coordination: namespace, ReservationID: receipt.ID, ReservationState: "reserved", AdmissionAttempt: string(attempt), Text: "Reserved shared checkout"})
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout}
	_, err = h.launchWorker(ctx, req, now, "")
	if err == nil {
		t.Fatal("lost Run reply accepted")
	}
	select {
	case method := <-runs:
		if method != "terminal.run" {
			t.Fatalf("unexpected method %s", method)
		}
	default:
		t.Fatalf("Run was not reached: %v", err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(repo, "", "")
	h.launchAuthority = mockLaunchAuthority{}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Intents[0].State != "ambiguous" || task.Intents[0].ReservationID != receipt.ID {
		t.Fatalf("lost claim: %+v", task.Intents)
	}
	ledger, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if err = json.Unmarshal(ledger, &rows); err != nil || len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].State != "uncertain" || rows[0].Claim != "1" {
		t.Fatalf("original shared claim not retained: %s, %v", ledger, err)
	}
	t.Logf("the real resolver retained receipt %s with state %s and dispatch claim %s after Run reply loss and reopen", rows[0].ID, rows[0].State, rows[0].Claim)
	if out, err = reserve("native-contender", "native-contender"); err == nil {
		t.Fatalf("native contender was admitted: %s", out)
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || !strings.Contains(string(out), "sum-route: checkout-writer-active") || !strings.Contains(string(out), `"diagnostic":"checkout-writer-active"`) {
		t.Fatalf("native contender did not hit the shared writer claim: %s %v", out, err)
	}
	t.Log("native contender: exit 2, checkout-writer-active")
	other, err := h.store.CreateTask(ctx, "work", "create-contender", "Thread contender", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	other, err = startStoreTaskForTest(h.store, ctx, "work", other.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	req.TaskID = other.ID
	if _, err = h.launchWorker(ctx, req, now, ""); err == nil || !strings.Contains(err.Error(), "settle the claimed writer first") {
		t.Fatalf("Thread contender did not hit the saved writer hold: %v", err)
	}
	t.Logf("Thread contender: %s", err)
	select {
	case method := <-runs:
		t.Fatalf("another operation was sent: %s", method)
	default:
	}
	original := task.Intents[0]
	observationMu.Lock()
	observation = map[string]any{"address": "t7", "name": "different-worker", "cwd": original.Cwd, "state": "finished", "labels": map[string]string{"sum_task": "1", "sum_attempt": "1"}}
	observationMu.Unlock()
	listed, err := json.Marshal([]map[string]any{{"address": "t7", "name": original.Name, "state": "finished", "labels": map[string]string{"sum_task": "1", "sum_attempt": "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	listBin := filepath.Join(dir, "mock-hc-list")
	if err = exectest.WriteFile(listBin, []byte("#!/bin/sh\nprintf '%s\\n' '"+string(listed)+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	h.SetLauncher(realLauncher{bin: listBin})
	recovered, err := h.reconcileWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout}, now)
	if err != nil {
		t.Fatalf("contradictory terminal observation: %v", err)
	}
	if len(recovered.Intents) != 1 || recovered.Intents[0].Outcome == "finished" {
		t.Fatalf("different worker settled original intent: %+v", recovered.Intents)
	}
	ledger, err = exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil || json.Unmarshal(ledger, &rows) != nil || len(rows) != 1 || rows[0].State != "uncertain" || rows[0].Claim != "1" {
		t.Fatalf("contradiction released the original claim: %s %v", ledger, err)
	}
	selectionID := task.Selection.ID
	otherEffect, err := h.store.BeginAdmissionEffect(ctx, "work", task.ID, selectionID, receipt.ID, store.AdmissionEffect{Operation: "release", Reservation: receipt.ID, Assignment: "task-1-selection", Namespace: namespace, Checkout: checkout, Task: "task-1", Role: "worker", Template: "pin", PolicyRevision: "policy", TemplateRevision: "template", Expected: "released"})
	if err != nil {
		t.Fatal(err)
	}
	beforeRefusal := string(ledger)
	refusal, refusalErr := exec.Command(binary, "release", "--coordination-dir", namespace, "--reservation-id", receipt.ID, "--expect-state", "uncertain", "--expect-assignment-id", "task-1-selection", "--expect-role", "worker", "--expect-template", "pin", "--expect-task-id", "task-1").CombinedOutput()
	if exit, ok := refusalErr.(*exec.ExitError); !ok || exit.ExitCode() != 2 || !strings.Contains(string(refusal), "sum-route: reservation-not-releasable") || !strings.Contains(string(refusal), `"diagnostic":"reservation-not-releasable"`) {
		t.Fatalf("the real resolver did not give the qualified release refusal: %s %v", refusal, refusalErr)
	}
	ledger, err = exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil || string(ledger) != beforeRefusal || json.Unmarshal(ledger, &rows) != nil || len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].State != "uncertain" || rows[0].Claim != "1" {
		t.Fatalf("the refused release changed the shared receipt: %s %v", ledger, err)
	}
	t.Logf("the real resolver refused the unrelated release without changing its receipt: %s", strings.TrimSpace(string(refusal)))
	observationMu.Lock()
	observation["name"] = original.Name
	observationMu.Unlock()
	interrupted, cancel := context.WithCancel(ctx)
	dropped := &droppedSettlementReply{delegate: route.DiscoverInvoker{Root: repo}, cancel: cancel}
	h.SetRoutes(dropped)
	_, _ = h.reconcileWorker(interrupted, protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout}, now)
	if dropped.writes != 0 {
		t.Fatalf("settlement overlapped the pending release: writes=%d", dropped.writes)
	}
	if err = h.store.EndAdmissionEffect(ctx, "work", task.ID, selectionID, receipt.ID, otherEffect); err != nil {
		t.Fatal(err)
	}
	_, _ = h.reconcileWorker(interrupted, protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout}, now)
	cancel()
	if dropped.writes != 1 {
		t.Fatalf("did not drop a real settlement reply: writes=%d", dropped.writes)
	}
	ledger, err = exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil || json.Unmarshal(ledger, &rows) != nil || len(rows) != 1 || rows[0].State != "settled" || rows[0].Claim != "1" {
		t.Fatalf("resolver did not write the original receipt before reply loss: %s %v", ledger, err)
	}
	t.Logf("the real resolver wrote receipt %s as settled with dispatch claim %s before its reply was dropped", rows[0].ID, rows[0].Claim)
	otherEffect = seedPriorAdmissionEffect(t, h, task.ID, selectionID, store.AdmissionEffect{Operation: "release", Reservation: receipt.ID, Assignment: "task-1-selection", Namespace: namespace, Checkout: checkout, Task: "task-1", Role: "worker", Template: "pin", PolicyRevision: "policy", TemplateRevision: "template", Expected: "released"})
	t.Log("seeded an additional unresolved operation to represent a pre-existing overlapping journal")
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(repo, "", "")
	h.SetLauncher(realLauncher{bin: listBin})
	h.SetRoutes(dropped)
	recovered, err = h.reconcileWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout}, now)
	if err != nil {
		t.Fatalf("exact terminal settlement after resolver reply loss: %v", err)
	}
	if dropped.writes != 1 {
		t.Fatalf("settlement mutation was repeated: %d", dropped.writes)
	}
	t.Log("after reopen, the exact receipt was consumed without a second settlement mutation")
	seen, err := h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || seen.Selection == nil {
		t.Fatalf("read operations after settlement: %+v %v", seen.Selection, err)
	}
	fields := map[string]string{}
	if json.Unmarshal([]byte(seen.Selection.AdmissionAttempt), &fields) != nil {
		t.Fatal("operation journal is unreadable")
	}
	var pending []string
	for key := range fields {
		if strings.HasPrefix(key, "effect:") {
			pending = append(pending, key)
		}
	}
	if len(pending) != 1 || pending[0] != otherEffect {
		t.Fatalf("settlement recovery did not isolate its operation: %v", pending)
	}
	t.Log("the seeded unrelated release remained pending after settlement recovery and reopen")
	laterEffect := seedPriorAdmissionEffect(t, h, task.ID, selectionID, store.AdmissionEffect{Operation: "commit", Reservation: receipt.ID, Assignment: "task-1-selection", Namespace: namespace, Checkout: checkout, Task: "task-1", Role: "worker", Template: "pin", PolicyRevision: "policy", TemplateRevision: "template", Expected: "active", Claim: "1"})
	if err = h.store.EndAdmissionEffect(ctx, "work", task.ID, selectionID, receipt.ID, otherEffect); err != nil {
		t.Fatal(err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	seen, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || seen.Selection == nil || strings.Contains(seen.Selection.AdmissionAttempt, otherEffect) || !strings.Contains(seen.Selection.AdmissionAttempt, laterEffect) {
		t.Fatalf("the late qualified refusal changed another operation: %+v %v", seen.Selection, err)
	}
	t.Log("clearing the seeded release preserved the other pending operation after reopen")
	if err = h.store.EndAdmissionEffect(ctx, "work", task.ID, selectionID, receipt.ID, laterEffect); err != nil {
		t.Fatal(err)
	}
	if len(recovered.Intents) != 1 || recovered.Intents[0].Outcome != "finished" {
		t.Fatalf("original worker not settled: %+v", recovered.Intents)
	}
	ledger, err = exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil || json.Unmarshal(ledger, &rows) != nil || len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].State != "settled" || rows[0].Claim != "1" {
		t.Fatalf("original receipt not settled: %s %v", ledger, err)
	}
	if out, err = reserve("native-after-settlement", "native-after-settlement"); err != nil {
		t.Fatalf("settled receipt still blocks native: %s %v", out, err)
	}
	t.Log("exact original terminal observation settled the matching receipt and allowed a native reservation")
}
