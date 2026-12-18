package host

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestApprovedCanceledHelloSettlesExactSharedClaim(t *testing.T) {
	repo, binary, dir, checkout, namespace, receiptID, listener := sharedNonstartFixture(t)
	receipt := struct {
		ID string `json:"reservation_id"`
	}{ID: receiptID}
	var err error
	ctx, methods := sharedNonstartSocket(t, listener, false)

	h, task, runtimeDir, now := sharedNonstartHost(t, ctx, repo, dir, checkout, namespace, receipt.ID, mockLaunchAuthority{})
	req := protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout}
	_, err = h.launchWorker(ctx, req, now, "")
	if err == nil {
		t.Fatal("canceled hello accepted")
	}
	expectTwoHellos(t, methods)
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	seen, err := h.store.InspectTask(context.Background(), "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "nonstart" {
		t.Fatalf("nonstart not durable: %+v", seen.Intents)
	}
	data, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].State != "failed" || rows[0].Claim != "1" {
		t.Fatalf("exact claim not settled after nonstart: %s", data)
	}
}

func TestApprovedPostClaimAuthorityRefusalSettlesExactClaim(t *testing.T) {
	repo, binary, dir, checkout, namespace, receiptID, listener := sharedNonstartFixture(t)
	receipt := struct {
		ID string `json:"reservation_id"`
	}{ID: receiptID}
	var err error
	ctx, methods := sharedNonstartSocket(t, listener, true)

	h, task, runtimeDir, now := sharedNonstartHost(t, ctx, repo, dir, checkout, namespace, receipt.ID, &refuseAfterClaimAuthority{})
	req := protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout}
	_, err = h.launchWorker(ctx, req, now, "")
	if err == nil {
		t.Fatal("canceled hello accepted")
	}
	expectOneHello(t, methods)
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	seen, err := h.store.InspectTask(context.Background(), "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "nonstart" {
		t.Fatalf("nonstart not durable: %+v", seen.Intents)
	}
	data, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].State != "failed" || rows[0].Claim != "1" {
		t.Fatalf("exact claim not settled after nonstart: %s", data)
	}
}

type dropNonstartReply struct {
	delegate   route.Invoker
	writes     int
	unreadable bool
}

func (d *dropNonstartReply) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if d.unreadable && len(args) > 0 && args[0] == "reservations" {
		return route.Envelope{}, errors.New("unreadable ledger")
	}
	if len(args) > 0 && args[0] == "reconcile" && containsArg(args, "failed") {
		d.writes++
		if d.writes > 1 {
			return route.Envelope{}, errors.New("nonstart settlement repeated")
		}
		env, err := d.delegate.Invoke(ctx, checkout, target, timeout, args)
		if err == nil && env.State == "completed" {
			return route.Envelope{}, errors.New("lost settlement reply")
		}
		return env, err
	}
	return d.delegate.Invoke(ctx, checkout, target, timeout, args)
}
func TestApprovedLostNonstartSettlementReplyIsNotRepeated(t *testing.T) {
	repo, binary, dir, checkout, namespace, receiptID, listener := sharedNonstartFixture(t)
	receipt := struct {
		ID string `json:"reservation_id"`
	}{ID: receiptID}
	var err error
	ctx, methods := sharedNonstartSocket(t, listener, false)

	h, task, runtimeDir, now := sharedNonstartHost(t, ctx, repo, dir, checkout, namespace, receipt.ID, mockLaunchAuthority{})
	dropped := &dropNonstartReply{delegate: h.routesOf()}
	h.SetRoutes(dropped)
	req := protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout}
	_, err = h.launchWorker(ctx, req, now, "")
	if err == nil {
		t.Fatal("canceled hello accepted")
	}
	expectTwoHellos(t, methods)
	if dropped.writes != 1 {
		t.Fatalf("nonstart settlement was not submitted before reopening: %d", dropped.writes)
	}
	effectKey, effectValue := sharedPendingNonstart(t, h, task.ID, now, binary, checkout, namespace, receipt.ID)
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
	h.SetLauncher(&scriptedLauncher{t: t, dir: runtimeDir, listOK: true})
	_, reconcileErr := h.reconcileWorker(context.Background(), protocol.Request{Space: "work", TaskID: task.ID}, now)
	if dropped.writes != 1 {
		t.Fatalf("nonstart settlement repeated or absent: %d", dropped.writes)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "nonstart" {
		t.Fatalf("nonstart not durable: %+v", seen.Intents)
	}
	var after map[string]string
	if seen.Selection == nil || json.Unmarshal([]byte(seen.Selection.AdmissionAttempt), &after) != nil {
		t.Fatal("missing journal after recovery")
	}
	if value, exists := after[effectKey]; exists && value != effectValue {
		t.Fatal("recovery changed the original pending effect")
	}
	if reconcileErr != nil {
		t.Fatalf("matching receipt did not recover: %v", reconcileErr)
	}
	if after[effectKey] != "" {
		t.Fatal("successful recovery left the original effect pending")
	}
	for key := range after {
		if strings.HasPrefix(key, "effect:") && key != effectKey {
			t.Fatalf("unexpected pending effect: %s", key)
		}
	}

	data, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].State != "failed" || rows[0].Claim != "1" {
		t.Fatalf("exact claim not settled after nonstart: %s", data)
	}
}

func TestApprovedUnreadableRecoveryPreservesExactEffect(t *testing.T) {
	repo, binary, dir, checkout, namespace, receiptID, listener := sharedNonstartFixture(t)
	receipt := struct {
		ID string `json:"reservation_id"`
	}{ID: receiptID}
	var err error
	ctx, methods := sharedNonstartSocket(t, listener, false)

	h, task, runtimeDir, now := sharedNonstartHost(t, ctx, repo, dir, checkout, namespace, receipt.ID, mockLaunchAuthority{})
	dropped := &dropNonstartReply{delegate: h.routesOf()}
	h.SetRoutes(dropped)
	req := protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout}
	_, err = h.launchWorker(ctx, req, now, "")
	if err == nil {
		t.Fatal("canceled hello accepted")
	}
	expectTwoHellos(t, methods)
	if dropped.writes != 1 {
		t.Fatalf("nonstart settlement was not submitted before reopening: %d", dropped.writes)
	}
	effectKey, effectValue := sharedPendingNonstart(t, h, task.ID, now, binary, checkout, namespace, receipt.ID)
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(repo, "", "")
	dropped.unreadable = true
	h.SetRoutes(dropped)
	h.SetLauncher(&scriptedLauncher{t: t, dir: runtimeDir, listOK: true})
	_, reconcileErr := h.reconcileWorker(context.Background(), protocol.Request{Space: "work", TaskID: task.ID}, now)
	if dropped.writes != 1 {
		t.Fatalf("nonstart settlement repeated or absent: %d", dropped.writes)
	}
	seen, err := h.store.InspectTask(context.Background(), "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "nonstart" {
		t.Fatalf("nonstart not durable: %+v", seen.Intents)
	}
	var after map[string]string
	if seen.Selection == nil || json.Unmarshal([]byte(seen.Selection.AdmissionAttempt), &after) != nil {
		t.Fatal("missing journal after recovery")
	}
	if value, exists := after[effectKey]; exists && value != effectValue {
		t.Fatal("recovery changed the original pending effect")
	}
	if reconcileErr == nil {
		t.Fatal("unreadable receipt was reported recovered")
	}
	if after[effectKey] != effectValue {
		t.Fatal("unreadable recovery lost the original pending effect")
	}
	for key := range after {
		if strings.HasPrefix(key, "effect:") && key != effectKey {
			t.Fatalf("unexpected pending effect: %s", key)
		}
	}

	data, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receipt.ID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(data, &rows) != nil || len(rows) != 1 || rows[0].ID != receipt.ID || rows[0].State != "failed" || rows[0].Claim != "1" {
		t.Fatalf("exact claim not settled after nonstart: %s", data)
	}
}

func expectTwoHellos(t *testing.T, methods <-chan string) {
	t.Helper()
	for i := 0; i < 2; i++ {
		select {
		case method, ok := <-methods:
			if !ok || method != "hello" {
				t.Fatalf("expected hello %d, got %q", i+1, method)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("missing hello %d", i+1)
		}
	}
	select {
	case method, ok := <-methods:
		if ok {
			t.Fatalf("unexpected HC method %q", method)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("HC recorder did not close")
	}
}

type refuseAfterClaimAuthority struct{ calls int }

func (a *refuseAfterClaimAuthority) VerifyLaunch(ctx context.Context, task store.WorkTask, core hcclient.CoreIdentity) (launchAuthority, error) {
	a.calls++
	if a.calls > 1 {
		return launchAuthority{}, errors.New("authority changed")
	}
	return (mockLaunchAuthority{}).VerifyLaunch(ctx, task, core)
}
func expectOneHello(t *testing.T, methods <-chan string) {
	t.Helper()
	select {
	case method, ok := <-methods:
		if !ok || method != "hello" {
			t.Fatalf("expected hello, got %q", method)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing hello")
	}
	select {
	case method, ok := <-methods:
		if ok {
			t.Fatalf("unexpected HC method %q", method)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("HC recorder did not close")
	}
}

func sharedNonstartFixture(t *testing.T) (string, string, string, string, string, string, net.Listener) {
	t.Helper()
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
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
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
	t.Cleanup(func() { _ = listener.Close() })
	t.Setenv("HC_SOCKET", socket)

	return repo, binary, dir, checkout, namespace, receipt.ID, listener
}

func sharedNonstartSocket(t *testing.T, listener net.Listener, postClaim bool) (context.Context, <-chan string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	methods := make(chan string, 2)
	go func() {
		defer close(methods)
		count := 2
		if postClaim {
			count = 1
		}
		for i := 0; i < count; i++ {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			dec, enc := json.NewDecoder(c), json.NewEncoder(c)
			var req struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
			}
			if dec.Decode(&req) != nil {
				c.Close()
				return
			}
			methods <- req.Method
			if !postClaim && i == 1 {
				cancel()
				c.Close()
				return
			}
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run", "terminal.get"}}})
			c.Close()
		}
	}()
	return ctx, methods
}

func sharedNonstartHost(t *testing.T, ctx context.Context, repo, dir, checkout, namespace, receiptID string, authority launchAuthorityVerifier) (*Host, store.WorkTask, string, int64) {
	t.Helper()
	runtimeDir := filepath.Join(dir, "runtime")
	h, err := Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetHelper(repo, "", "")
	h.launchAuthority = authority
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
	_, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: json.RawMessage(`{"harness":"grok","executable":"grok","command_argv":["grok"]}`), HelperState: "completed", Coordination: namespace, ReservationID: receiptID, ReservationState: "reserved", AdmissionAttempt: string(attempt), Text: "Reserved shared checkout"})
	if err != nil {
		t.Fatal(err)
	}
	return h, task, runtimeDir, now
}

func sharedPendingNonstart(t *testing.T, h *Host, taskID int64, now int64, binary, checkout, namespace, receiptID string) (string, string) {
	t.Helper()
	before, err := h.store.InspectTask(context.Background(), "work", taskID, now)
	if err != nil || before.Selection == nil {
		t.Fatalf("pending selection unavailable: %v", err)
	}
	var fields map[string]string
	if json.Unmarshal([]byte(before.Selection.AdmissionAttempt), &fields) != nil {
		t.Fatal("unreadable pending journal")
	}
	var effectKey, effectValue string
	for key, value := range fields {
		if strings.HasPrefix(key, "effect:") {
			if effectKey != "" {
				t.Fatal("multiple effects")
			}
			effectKey, effectValue = key, value
		}
	}
	var effect store.AdmissionEffect
	if effectKey == "" || json.Unmarshal([]byte(effectValue), &effect) != nil || effect.Operation != "reconcile" || effect.Reservation != receiptID || effect.Assignment != "task-1-selection" || effect.Checkout != checkout || effect.Namespace != namespace || effect.Task != "task-1" || effect.Role != "worker" || effect.Template != "pin" || effect.PolicyRevision != "policy" || effect.TemplateRevision != "template" || effect.Expected != "failed" || effect.Claim != "1" {
		t.Fatalf("wrong pending effect: %+v", effect)
	}
	ledgerBefore, err := exec.Command(binary, "reservations", "--coordination-dir", namespace, "--reservation-id", receiptID).Output()
	if err != nil {
		t.Fatal(err)
	}
	var receiptBefore []struct {
		ID    string `json:"reservation_id"`
		State string `json:"state"`
		Claim string `json:"dispatch_claim"`
	}
	if json.Unmarshal(ledgerBefore, &receiptBefore) != nil || len(receiptBefore) != 1 || receiptBefore[0].ID != receiptID || receiptBefore[0].State != "failed" || receiptBefore[0].Claim != "1" {
		t.Fatalf("wrong ledger before recovery: %s", ledgerBefore)
	}
	return effectKey, effectValue
}
