package host

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type changedMockAuthority struct{}

func (changedMockAuthority) VerifyLaunch(context.Context, store.WorkTask, hcclient.CoreIdentity) (launchAuthority, error) {
	return launchAuthority{Core: hcclient.CoreIdentity{ID: "mock-core", Generation: 1}, Host: "mock-host", Account: "different-account"}, nil
}

func TestApprovedSchemaReadbackUsesSeparateMockAuthority(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-success-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "core.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("HC_SOCKET", socket)
	var mu sync.Mutex
	var launch map[string]any
	methods := make(chan string, 4)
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
					ID     int            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if dec.Decode(&req) != nil {
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run", "terminal.get"}}})
				if dec.Decode(&req) != nil {
					return
				}
				methods <- req.Method
				mu.Lock()
				defer mu.Unlock()
				var result any
				switch req.Method {
				case "terminal.run":
					launch = req.Params
					result = map[string]any{"address": "t7"}
				case "terminal.get":
					if launch == nil {
						return
					}
					result = map[string]any{"address": "t7", "name": launch["name"], "cwd": launch["cwd"], "argv": launch["argv"], "labels": launch["labels"], "state": "live", "status": "idle"}
				default:
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
			}()
		}
	}()
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	h.launchAuthority = mockLaunchAuthority{}
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Schema launch", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(dir, "checkout")
	if err = os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	result, err := h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd}, now, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Writer == nil || result.Writer.Address != "t7" || len(result.Intents) != 1 || result.Intents[0].OriginalHost != "mock-host" || result.Intents[0].OriginalAccount != "mock-account" {
		t.Fatalf("bad published launch: %+v", result)
	}
	if first, second := <-methods, <-methods; first != "terminal.run" || second != "terminal.get" {
		t.Fatalf("unexpected operations %s, %s", first, second)
	}
	mu.Lock()
	noNotify, ok := launch["no_notify"].(bool)
	mu.Unlock()
	if !ok || !noNotify {
		t.Fatal("managed HC Run did not suppress automatic parent notifications")
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	recoveryDir := filepath.Join(dir, "recovery-runtime")
	h, err = Open(recoveryDir)
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.CreateTask(ctx, "work", "create-recovery", "Recover pending worker", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	cwd, err = canonicalPath(cwd)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := h.store.BeginLaunch(ctx, "work", task.ID, store.LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd, OriginalHost: "mock-host", OriginalAccount: "mock-account", OriginalCoreID: "mock-core", OriginalCoreGeneration: 1, CommandIdentity: store.CommandDigest([]string{"grok"})})
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.RecordLaunch(ctx, intent.ID, store.LaunchRecord{Kind: "started", Address: "t7", Host: "mock-host", Workspace: intent.Cwd, Account: "mock-account", Pending: true}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	launch = map[string]any{"name": intent.Name, "cwd": intent.Cwd, "argv": []string{"grok"}, "labels": map[string]string{"sum_task": "1", "sum_attempt": "1"}}
	mu.Unlock()
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(recoveryDir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	h.launchAuthority = changedMockAuthority{}
	result, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	recoveryRequest := protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: intent.Cwd}
	if err = h.publishPending(ctx, recoveryRequest, result, result.Intents[0], now); err == nil {
		t.Fatal("recovery accepted a different account")
	}
	if method := <-methods; method != "terminal.get" {
		t.Fatalf("refusal sent %s", method)
	}
	result, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || result.Writer == nil || result.Writer.Claimed {
		t.Fatalf("mismatched account published a writer: %+v %v", result.Writer, err)
	}
	h.launchAuthority = mockLaunchAuthority{}
	if err = h.publishPending(ctx, recoveryRequest, result, result.Intents[0], now); err != nil {
		t.Fatalf("qualified recovery: %v", err)
	}
	result, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil || result.Writer == nil || !result.Writer.Claimed {
		t.Fatalf("recovery did not publish original writer: %+v %v", result.Writer, err)
	}
	if method := <-methods; method != "terminal.get" {
		t.Fatalf("recovery sent %s", method)
	}
}

type cancelFinalAuthority struct {
	calls  int
	cancel context.CancelFunc
}

func (a *cancelFinalAuthority) VerifyLaunch(_ context.Context, _ store.WorkTask, _ hcclient.CoreIdentity) (launchAuthority, error) {
	a.calls++
	if a.calls == 3 {
		a.cancel()
	}
	return launchAuthority{Core: hcclient.CoreIdentity{ID: "mock-core", Generation: 1}, Host: "mock-host", Account: "mock-account"}, nil
}

func TestApprovedCanceledFinalSaveKeepsUnclaimedAddress(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-success-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "core.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("HC_SOCKET", socket)
	var mu sync.Mutex
	var launch map[string]any
	methods := make(chan string, 4)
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
					ID     int            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if dec.Decode(&req) != nil {
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run", "terminal.get"}}})
				if dec.Decode(&req) != nil {
					return
				}
				methods <- req.Method
				mu.Lock()
				defer mu.Unlock()
				var result any
				switch req.Method {
				case "terminal.run":
					launch = req.Params
					result = map[string]any{"address": "t7"}
				case "terminal.get":
					if launch == nil {
						return
					}
					result = map[string]any{"address": "t7", "name": launch["name"], "cwd": launch["cwd"], "argv": launch["argv"], "labels": launch["labels"], "state": "live", "status": "idle"}
				default:
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
			}()
		}
	}()
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.launchAuthority = &cancelFinalAuthority{cancel: cancel}
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Schema launch", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(dir, "checkout")
	if err = os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	_, err = h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd}, now, "")
	if err == nil {
		t.Fatal("canceled launch was accepted")
	}
	seen, e := h.store.InspectTask(context.Background(), "work", task.ID, now)
	if e != nil {
		t.Fatal(e)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].Address != "t7" || (seen.Writer != nil && seen.Writer.Claimed) {
		t.Fatalf("canceled final save lost unclaimed address: %+v", seen)
	}
}
