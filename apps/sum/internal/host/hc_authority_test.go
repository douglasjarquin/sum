package host

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestApprovedLaunchRefusesUnboundMachineAndAccount(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-auth-")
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
	methods := make(chan string, 2)
	go func() {
		c, e := listener.Accept()
		if e != nil {
			return
		}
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
		methods <- req.Method
		_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run", "terminal.get"}}})
		if dec.Decode(&req) == nil {
			methods <- req.Method
		}
	}()
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	h.launchAuthority = nil
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Authority unavailable", "on-request", now)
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
	if err == nil || err.Error() != "launch refused: machine and account authority cannot be verified" {
		t.Fatalf("unbound authority: %v", err)
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 0 {
		t.Fatalf("created intent without authority: %+v", task.Intents)
	}
	if method := <-methods; method != "hello" {
		t.Fatalf("unexpected method %s", method)
	}
	select {
	case method := <-methods:
		t.Fatalf("sent %s without authority", method)
	default:
	}
}
