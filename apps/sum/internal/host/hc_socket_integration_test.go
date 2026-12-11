package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type socketHCCore struct {
	socket string
	coreID string

	mu                sync.Mutex
	runParams         map[string]any
	runCount          int
	getCount          int
	helloCount        int
	foreignAfterHello int
	foreignID         string
}

func startSocketHCCore(t *testing.T, dir string) *socketHCCore {
	t.Helper()
	fixture := &socketHCCore{socket: filepath.Join(dir, "core.sock"), coreID: "socket-core"}
	listener, err := net.Listen("unix", fixture.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go fixture.serve(conn)
		}
	}()
	return fixture
}

func (f *socketHCCore) serve(conn net.Conn) {
	defer conn.Close()
	dec := json.NewDecoder(conn)
	enc := json.NewEncoder(conn)
	for {
		var req struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if dec.Decode(&req) != nil {
			return
		}
		switch req.Method {
		case "hello":
			f.mu.Lock()
			f.helloCount++
			coreID := f.coreID
			if f.foreignAfterHello != 0 && f.helloCount > f.foreignAfterHello {
				coreID = f.foreignID
			}
			f.mu.Unlock()
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.23", "core": map[string]any{"id": coreID}, "methods": []string{"terminal.run", "terminal.get"}, "framed": false, "features": []string{}}})
		case "terminal.run":
			var params map[string]any
			if json.Unmarshal(req.Params, &params) != nil {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "invalid_params"}})
				continue
			}
			f.mu.Lock()
			f.runCount++
			f.runParams = params
			f.mu.Unlock()
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": socketTerminal(params)})
		case "terminal.get":
			var params struct {
				Terminal string `json:"terminal"`
			}
			if json.Unmarshal(req.Params, &params) != nil || params.Terminal != "t1" {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "not_found"}})
				continue
			}
			f.mu.Lock()
			f.getCount++
			run := f.runParams
			f.mu.Unlock()
			if run == nil {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "not_found"}})
				continue
			}
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": socketTerminal(run)})
		default:
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "unsupported"}})
		}
	}
}

func socketTerminal(params map[string]any) map[string]any {
	name, _ := params["name"].(string)
	cwd, _ := params["cwd"].(string)
	labels, _ := params["labels"].(map[string]any)
	return map[string]any{
		"address": "t1", "name": name, "argv": []string{"grok"}, "cwd": cwd, "state": "live", "created_ms": 1,
		"screen": "exact", "cols": 80, "rows": 24, "labels": labels, "template": "pin", "turn": 0, "notify": false,
	}
}

func (f *socketHCCore) counts() (int, int, map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	params := map[string]any{}
	for key, value := range f.runParams {
		params[key] = value
	}
	return f.runCount, f.getCount, params
}

func TestApprovedSocketLaunchPublishesThroughRealGovernedReservation(t *testing.T) {
	repo, _ := realResolverRepo(t)
	dir, err := os.MkdirTemp("/tmp", "sum-socket-launch-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	core := startSocketHCCore(t, dir)
	t.Setenv("HC_SOCKET", core.socket)
	t.Setenv("SUM_ACCOUNT_EVIDENCE", "work-account")
	checkout := filepath.Join(dir, "checkout")
	namespace := filepath.Join(dir, "coord")
	for _, path := range []string{checkout, namespace} {
		if err = os.Mkdir(path, 0700); err != nil {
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
	policy := filepath.Join(dir, "policy.json")
	body := []byte(`{"version":1,"templates":{"pin":{"max_concurrent":1,"approved":{"executable":"/bin/true","permission":"inherited","launch_digest":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}}},"roles":{}}`)
	if err = os.WriteFile(policy, body, 0600); err != nil {
		t.Fatal(err)
	}
	revision := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(repo, "", "")
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Socket governed launch", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.StartTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	machine, err := localMachineIdentity()
	if err != nil {
		t.Fatal(err)
	}
	attempt, _ := json.Marshal(map[string]string{"host": machine, "account": "work-account"})
	launch, _ := json.Marshal(map[string]any{"harness": "grok", "executable": "grok", "command_argv": []string{"grok"}, "host": machine})
	_, err = h.store.SaveSelection(ctx, "work", task.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: launch, AdmissionAttempt: string(attempt), HelperState: "completed", PolicyPath: policy, PolicyRevision: revision, TemplateRevision: "template", Text: "Qualified governed selection"})
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Space: "work", TaskID: task.ID, Cwd: checkout, Coordination: namespace}
	if err = h.reserveCheckout(ctx, req, &task, checkout); err != nil {
		t.Fatalf("real governed reserve: %v", err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || task.Selection == nil || task.Selection.ReservationID == "" || task.Selection.ReservationState != admission.Reserved {
		t.Fatalf("reserve state %+v error %v", task.Selection, err)
	}
	req.Profile = "pin"
	req.Harness = "grok"
	req.Argv = []string{"grok"}
	req.AccountEvidence = []string{"work-account"}
	req.Parentage = "no_parent"
	task, err = h.launchWorker(ctx, req, now)
	if err != nil {
		t.Fatalf("socket launch through governed reservation: %v", err)
	}
	if task.Writer == nil || !task.Writer.Claimed || task.Writer.Address != "t1" || len(task.Intents) != 1 {
		t.Fatalf("writer publication: %+v", task)
	}
	intent := task.Intents[0]
	if intent.OriginalCoreID != core.coreID || intent.OriginalCoreGeneration != 1 || intent.OriginalHost != machine || intent.OriginalAccount != "work-account" || intent.ReservationID == "" {
		t.Fatalf("original launch binding: %+v", intent)
	}
	if task.Selection == nil || task.Selection.ReservationState != admission.Active {
		t.Fatalf("governed reservation after publication: %+v", task.Selection)
	}
	runs, gets, params := core.counts()
	if runs != 1 || gets == 0 {
		t.Fatalf("socket operation counts run=%d get=%d", runs, gets)
	}
	if params["no_parent"] != true || params["name"] != intent.Name || params["cwd"] != checkout {
		t.Fatalf("terminal.run params: %+v", params)
	}
	if on, ok := params["on"]; ok && on != nil && on != "" {
		t.Fatalf("remote route reached terminal.run: %+v", params)
	}
	labels, _ := params["labels"].(map[string]any)
	if labels["sum_task"] != "1" || labels["sum_attempt"] != "1" {
		t.Fatalf("terminal.run labels: %+v", labels)
	}
	argv, _ := params["argv"].([]any)
	if len(argv) != 1 || argv[0] != "pin" {
		t.Fatalf("terminal.run argv: %+v", params["argv"])
	}
	observed, err := h.readbackForIntent(ctx, intent, "t1")
	if err != nil {
		t.Fatal(err)
	}
	observed, err = h.qualifyLiveAuthority(ctx, task, intent, observed)
	if err != nil {
		t.Fatal(err)
	}
	if !qualifiedLiveWorker(intent, task.ID, "t1", observed) || observed.Host != machine || observed.Account != "work-account" {
		t.Fatalf("qualified socket readback: %+v", observed)
	}
	h.settleLaunchReservation(ctx, req, task, &intent, "finished")
	owner, err := h.store.SelectionByReservation(ctx, task.ID, intent.ReservationID)
	if err != nil || owner == nil || owner.ReservationState != admission.Settled {
		t.Fatalf("governed settlement owner: %+v error %v", owner, err)
	}
	receipts, _, err := h.reservationView(ctx, policy, namespace, checkout, intent.ReservationID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(receipts) != 1 || receipts[0].ID != intent.ReservationID || receipts[0].State != admission.Settled || !claimOwned(receipts[0], intent.ID) {
		t.Fatalf("governed settlement receipts: %+v", receipts)
	}
}
