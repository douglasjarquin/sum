package host

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestApprovedCanceledHelloDoesNotDispatchOrCreateIntent(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-preflight-")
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
	sawHello := make(chan struct{})
	go func() {
		c, e := listener.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		var request struct {
			Method string `json:"method"`
		}
		if json.NewDecoder(c).Decode(&request) == nil && request.Method == "hello" {
			close(sawHello)
			var next any
			_ = json.NewDecoder(c).Decode(&next)
		}
	}()
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(context.Background(), "work", "create", "Preflight cancellation", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(h.store, context.Background(), "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(dir, "checkout")
	if err = os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, e := h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd}, now, "")
		done <- e
	}()
	select {
	case <-sawHello:
	case <-time.After(time.Second):
		t.Fatal("preflight hello was not received")
	}
	cancel()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("canceled preflight succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("preflight did not stop")
	}
	task, err = h.store.InspectTask(context.Background(), "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 0 || task.Writer != nil {
		t.Fatalf("preflight cancellation created custody: %+v", task)
	}
}
