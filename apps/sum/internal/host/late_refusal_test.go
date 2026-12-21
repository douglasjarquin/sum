package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type delayedRealRefusal struct {
	delegate                       route.Invoker
	binary, namespace, reservation string
	arrived                        chan route.Envelope
	release                        chan struct{}
	writes                         int
}

func (d *delayedRealRefusal) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) == 0 || args[0] != "release" {
		return d.delegate.Invoke(ctx, checkout, target, timeout, args)
	}
	d.writes++
	if d.writes != 1 {
		return route.Envelope{}, errors.New("release mutation repeated")
	}
	output, err := exec.CommandContext(ctx, d.binary, "commit", "--coordination-dir", d.namespace, "--reservation-id", d.reservation, "--policy-revision", "policy", "--template-revision", "template").CombinedOutput()
	if err != nil {
		return route.Envelope{}, fmt.Errorf("competing commit: %s: %w", output, err)
	}
	envelope, err := d.delegate.Invoke(ctx, checkout, target, timeout, args)
	d.arrived <- envelope
	select {
	case <-d.release:
	case <-ctx.Done():
		return route.Envelope{}, ctx.Err()
	}
	return envelope, err
}

func TestApprovedLateRealRefusalClearsOnlyItsOwnHostOperation(t *testing.T) {
	t.Parallel()
	_, source, _, _ := runtime.Caller(0)
	repo := filepath.Clean(filepath.Join(filepath.Dir(source), "../../../.."))
	binary := filepath.Join(repo, "tools/route/target/release/sum-route")
	if _, err := os.Stat(binary); err != nil {
		t.Skip("qualified local resolver artifact is not built")
	}
	dir, err := os.MkdirTemp("/tmp", "sum-late-refusal-")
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
	out, err := exec.Command(binary, "reserve", "--coordination-dir", namespace, "--task-id", "task-1", "--assignment-id", "task-1-selection", "--role", "worker", "--template", "pin", "--policy-revision", "policy", "--template-revision", "template", "--checkout", checkout).CombinedOutput()
	if err != nil {
		t.Fatalf("reserve: %s %v", out, err)
	}
	var receipt struct {
		ID string `json:"reservation_id"`
	}
	if json.Unmarshal(out, &receipt) != nil || receipt.ID == "" {
		t.Fatalf("reserve response: %s", out)
	}
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(repo, "", "")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Late refusal", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	attempt, _ := json.Marshal(map[string]string{"assignment": "task-1-selection", "namespace": namespace, "checkout": checkout, "task": "task-1", "role": "worker", "template": "pin", "policy_revision": "policy", "template_revision": "template"})
	selection, err := h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", HelperState: "completed", Coordination: namespace, ReservationID: receipt.ID, ReservationState: "reserved", AdmissionAttempt: string(attempt), Text: "Reserved checkout"})
	if err != nil {
		t.Fatal(err)
	}
	delayed := &delayedRealRefusal{delegate: route.DiscoverInvoker{Root: repo}, binary: binary, namespace: namespace, reservation: receipt.ID, arrived: make(chan route.Envelope, 1), release: make(chan struct{})}
	h.SetRoutes(delayed)
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, e := h.admitWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Admission: "release", Cwd: checkout, Coordination: namespace}, now)
		result <- e
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("release handler did not stop after cancellation")
		}
	}()
	var envelope route.Envelope
	select {
	case envelope = <-delayed.arrived:
	case e := <-result:
		t.Fatalf("release did not reach resolver: %v", e)
	case <-ctx.Done():
		t.Fatalf("resolver did not return: %v", ctx.Err())
	}
	if route.QualifiedRefusal(envelope) != "reservation-state-changed" {
		t.Fatalf("not a qualified resolver refusal: %+v", envelope)
	}
	other := seedPriorAdmissionEffect(t, h, task.ID, selection.ID, store.AdmissionEffect{Operation: "reconcile", Reservation: receipt.ID, Assignment: "task-1-selection", Namespace: namespace, Checkout: checkout, Task: "task-1", Role: "worker", Template: "pin", PolicyRevision: "policy", TemplateRevision: "template", Expected: "settled", Claim: "1"})
	close(delayed.release)
	select {
	case err = <-result:
		if err == nil || err.Error() != "reservation-state-changed" {
			t.Fatalf("host did not deliver qualified refusal: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("host did not return its refusal: %v", ctx.Err())
	}
	if delayed.writes != 1 {
		t.Fatalf("host replayed the release mutation: %d", delayed.writes)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatalf("reopen host: %v", err)
	}
	defer h.Close()
	seen, err := h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || seen.Selection == nil {
		t.Fatalf("inspect: %+v %v", seen.Selection, err)
	}
	fields := map[string]string{}
	if json.Unmarshal([]byte(seen.Selection.AdmissionAttempt), &fields) != nil {
		t.Fatal("unreadable journal")
	}
	count := 0
	for key := range fields {
		if strings.HasPrefix(key, "effect:") {
			count++
			if key != other {
				t.Fatalf("refused operation remained pending: %s", key)
			}
		}
	}
	if count != 1 {
		t.Fatalf("late refusal cleared another operation: %+v", fields)
	}
	t.Log("the host consumed the real resolver's exit 2 reservation-state-changed refusal without replay; the other operation survived reopen")
}
