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
	socket  string
	coreID  string
	address string

	mu                 sync.Mutex
	runParams          map[string]any
	runCount           int
	getCount           int
	helloCount         int
	foreignAfterHello  int
	foreignID          string
	state              string
	stateOmit          bool
	stateEmpty         bool
	status             string
	screen             string
	observedArgv       []string
	workspaceOverride  *string
	templateOverride   *string
	templateOmit       bool
	templateNull       bool
	nameOverride       *string
	labelsOverride     map[string]any
	hangGet            bool
	delayGet           chan struct{}
	beforeGetResponse  func()
	beforeRunResponse  func()
	afterRunClose      func()
	afterGetClose      func()
	killLeavesLive     bool
	clearOnKeys        bool
	sendFailures       int
	killFailures       int
	readResultOverride map[string]any
	killMalformed      bool
	killNullResult     bool
	killResultMutate   func(map[string]any) map[string]any
	methodCounts       map[string]int
	methodParams       map[string]map[string]any
}

func startSocketHCCore(t *testing.T, dir string) *socketHCCore {
	t.Helper()
	fixture := &socketHCCore{
		socket: filepath.Join(dir, "core.sock"), coreID: "socket-core", address: "t1", state: "live", status: "idle",
		methodCounts: map[string]int{}, methodParams: map[string]map[string]any{},
	}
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

func copySocketParams(params map[string]any) map[string]any {
	if params == nil {
		return nil
	}
	copied := map[string]any{}
	for key, value := range params {
		copied[key] = value
	}
	return copied
}

func (f *socketHCCore) recordSocketMethod(method string, params map[string]any) {
	f.methodCounts[method]++
	f.methodParams[method] = copySocketParams(params)
}

func (f *socketHCCore) serve(conn net.Conn) {
	defer conn.Close()
	dec := json.NewDecoder(conn)
	enc := json.NewEncoder(conn)
	sawRun := false
	sawGet := false
	for {
		var req struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if dec.Decode(&req) != nil {
			f.mu.Lock()
			runClose := f.afterRunClose
			getClose := f.afterGetClose
			f.mu.Unlock()
			if sawRun && runClose != nil {
				runClose()
			}
			if sawGet && getClose != nil {
				getClose()
			}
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
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.23", "core": map[string]any{"id": coreID}, "methods": []string{"terminal.run", "terminal.get", "terminal.read", "terminal.send", "terminal.keys", "terminal.interrupt", "terminal.kill"}, "framed": false, "features": []string{}}})
		case "terminal.run":
			sawRun = true
			var params map[string]any
			if json.Unmarshal(req.Params, &params) != nil {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "invalid_params"}})
				continue
			}
			f.mu.Lock()
			f.runCount++
			f.runParams = copySocketParams(params)
			f.recordSocketMethod(req.Method, params)
			result := f.terminalLocked(params)
			beforeResponse := f.beforeRunResponse
			f.mu.Unlock()
			if beforeResponse != nil {
				beforeResponse()
			}
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		case "terminal.get":
			sawGet = true
			var params map[string]any
			if json.Unmarshal(req.Params, &params) != nil {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "invalid_params"}})
				continue
			}
			f.mu.Lock()
			f.getCount++
			f.recordSocketMethod(req.Method, params)
			hang := f.hangGet
			delay := f.delayGet
			f.mu.Unlock()
			if delay != nil {
				<-delay
			}
			if hang {
				select {}
			}
			f.mu.Lock()
			run := copySocketParams(f.runParams)
			var result map[string]any
			if run != nil && params["terminal"] == f.address {
				result = f.terminalLocked(run)
			}
			f.mu.Unlock()
			if result == nil {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "not_found"}})
				continue
			}
			f.mu.Lock()
			beforeResponse := f.beforeGetResponse
			f.mu.Unlock()
			if beforeResponse != nil {
				beforeResponse()
			}
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		case "terminal.read", "terminal.send", "terminal.keys", "terminal.interrupt", "terminal.kill":
			var params map[string]any
			if json.Unmarshal(req.Params, &params) != nil {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "invalid_params"}})
				continue
			}
			f.mu.Lock()
			f.recordSocketMethod(req.Method, params)
			missing := f.runParams == nil || params["terminal"] != f.address
			var result map[string]any
			sendErr := ""
			if !missing {
				switch req.Method {
				case "terminal.read":
					if f.readResultOverride != nil {
						result = copySocketParams(f.readResultOverride)
					} else {
						result = map[string]any{"text": f.screen, "complete": true, "how": "screen"}
					}
				case "terminal.send":
					if f.sendFailures > 0 {
						f.sendFailures--
						sendErr = "output has not settled"
					} else {
						result = map[string]any{"turn": 1, "started": true, "status": f.status}
					}
				case "terminal.keys":
					if f.clearOnKeys {
						f.screen = ""
						f.status = "idle"
					}
					result = map[string]any{"turn": 1, "status": f.status}
				case "terminal.interrupt":
					result = map[string]any{"outcome": "stopped", "key": "esc"}
				case "terminal.kill":
					if f.killFailures > 0 {
						f.killFailures--
						sendErr = "kill refused"
					} else {
						if !f.killLeavesLive {
							f.state = "finished"
							f.status = ""
						}
						if !f.killNullResult {
							result = f.terminalLocked(f.runParams)
							if f.killResultMutate != nil {
								result = f.killResultMutate(result)
							}
						}
					}
				}
			}
			killMalformed := f.killMalformed && req.Method == "terminal.kill" && !missing && sendErr == ""
			f.mu.Unlock()
			if killMalformed {
				_, _ = fmt.Fprintf(conn, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":\n", req.ID)
				continue
			}
			if missing {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "not_found"}})
				continue
			}
			if sendErr != "" {
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": sendErr}})
				continue
			}
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		default:
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"message": "unsupported"}})
		}
	}
}

func (f *socketHCCore) terminalLocked(params map[string]any) map[string]any {
	name, _ := params["name"].(string)
	if f.nameOverride != nil {
		name = *f.nameOverride
	}
	cwd, _ := params["cwd"].(string)
	if f.workspaceOverride != nil {
		cwd = *f.workspaceOverride
	}
	labels, _ := params["labels"].(map[string]any)
	if f.labelsOverride != nil {
		labels = copySocketParams(f.labelsOverride)
	}
	template := any("pin")
	if f.templateOverride != nil {
		template = *f.templateOverride
	}
	if f.templateNull {
		template = nil
	}
	argv := f.observedArgv
	if argv == nil {
		argv = []string{"grok"}
	}
	state := f.state
	if state == "" {
		state = "live"
	}
	status := f.status
	result := map[string]any{
		"address": f.address, "name": name, "argv": argv, "cwd": cwd, "created_ms": 1,
		"screen": "exact", "cols": 80, "rows": 24, "labels": labels, "turn": 0, "notify": false,
		"status": map[string]any{"state": status},
	}
	if f.stateEmpty {
		result["state"] = ""
	} else if !f.stateOmit {
		result["state"] = state
	}
	if !f.templateOmit {
		result["template"] = template
	}
	return result
}

func (f *socketHCCore) seedTerminal(params map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runParams = copySocketParams(params)
}

func (f *socketHCCore) setTerminalState(state, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = state
	f.status = status
}

func (f *socketHCCore) setScreen(screen string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.screen = screen
}

func (f *socketHCCore) failSends(count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendFailures = count
}

func (f *socketHCCore) failKills(count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killFailures = count
}

func (f *socketHCCore) methodParam(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return copySocketParams(f.methodParams[method])
}

func (f *socketHCCore) methodCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.methodCounts[method]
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
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.store.EditMemory(ctx, "work", "memory-governed-socket", "notes", "governed socket knowledge", "space", "", 0, "tester", "test", now); err != nil {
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
	task, err = h.launchWorker(ctx, req, now, "")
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
	knowledge, knowledgeOK := labels["sum_knowledge"].(string)
	if labels["sum_task"] != "1" || labels["sum_attempt"] != "1" || !knowledgeOK || len(knowledge) != 64 {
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
	firstReceipt := intent.ReservationID
	second, err := h.store.CreateTask(ctx, "work", "create-second", "Socket governed second attempt", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	second, err = startStoreTaskForTest(h.store, ctx, "work", second.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.store.SaveSelection(ctx, "work", second.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", Harness: "grok", Launch: launch, AdmissionAttempt: string(attempt), HelperState: "completed", PolicyPath: policy, PolicyRevision: revision, TemplateRevision: "template", Text: "Qualified governed selection"})
	if err != nil {
		t.Fatal(err)
	}
	second, err = h.store.InspectTask(ctx, "work", second.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	secondReq := protocol.Request{Space: "work", TaskID: second.ID, Cwd: checkout, Coordination: namespace}
	if err = h.reserveCheckout(ctx, secondReq, &second, checkout); err != nil {
		t.Fatalf("second governed reserve after settlement: %v", err)
	}
	second, err = h.store.InspectTask(ctx, "work", second.ID, now)
	if err != nil || second.Selection == nil || second.Selection.ReservationID == "" || second.Selection.ReservationID == firstReceipt || second.Selection.ReservationState != admission.Reserved {
		t.Fatalf("later attempt did not receive a distinct reserved receipt: first %s second %+v error %v", firstReceipt, second.Selection, err)
	}
}
