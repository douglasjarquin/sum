package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestApprovedSecondDialFailureRecordsNonstart(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-nonstart-")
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
	go func() {
		c, e := listener.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		var req struct {
			ID int `json:"id"`
		}
		if json.NewDecoder(c).Decode(&req) != nil {
			return
		}
		_ = listener.Close()
		_ = json.NewEncoder(c).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run"}}})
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
	task, err := h.store.CreateTask(ctx, "work", "create", "Dial failure", "on-request", now)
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
		t.Fatal("unavailable core accepted launch")
	}
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Intents[0].State != "nonstart" {
		t.Fatalf("failure before Run was not a nonstart: %+v", task.Intents)
	}
}

func TestApprovedCanceledSecondHelloRecordsNonstart(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-nonstart-")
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		c, e := listener.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		var req struct {
			ID int `json:"id"`
		}
		if json.NewDecoder(c).Decode(&req) != nil {
			return
		}
		_ = json.NewEncoder(c).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run"}}})
		c2, e := listener.Accept()
		if e != nil {
			return
		}
		defer c2.Close()
		if json.NewDecoder(c2).Decode(&req) != nil {
			return
		}
		cancel()

	}()
	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	h.launchAuthority = mockLaunchAuthority{}
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Dial failure", "on-request", now)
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
		t.Fatal("unavailable core accepted launch")
	}
	task, err = h.store.InspectTask(context.Background(), "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Intents[0].State != "nonstart" {
		t.Fatalf("failure before Run was not a nonstart: %+v", task.Intents)
	}
}

func TestApprovedCanceledReadbackPreservesRunAddress(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-nonstart-")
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for i := 0; i < 3; i++ {
			c, e := listener.Accept()
			if e != nil {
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
			if i == 2 {
				cancel()
				c.Close()
				return
			}
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run", "terminal.get"}}})
			if i == 1 {
				if dec.Decode(&req) != nil {
					c.Close()
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"address": "t7"}})
			}
			c.Close()
		}
	}()

	h, err := Open(filepath.Join(dir, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	h.launchAuthority = mockLaunchAuthority{}
	// The mock core stops accepting after the canceled readback, so started
	// containment can only time out; bound it instead of waiting 10 seconds.
	h.controlTimeout = 250 * time.Millisecond
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Dial failure", "on-request", now)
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
	started := time.Now()
	_, err = h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd}, now, "")
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("unavailable core accepted launch")
	}
	// The failed readback becomes a plain error, so a read on the core inside
	// the returned error can only come from started containment. Checking the
	// operation, not Timeout(), shows containment was attempted: its read may
	// end on the deadline or on a closed connection.
	var containRead *net.OpError
	if !errors.As(err, &containRead) || containRead.Op != "read" {
		t.Fatalf("started containment did not attempt its read on the core: %v", err)
	}
	task, err = h.store.InspectTask(context.Background(), "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Intents[0].State != "ambiguous" || task.Intents[0].Address != "t7" {
		t.Fatalf("canceled readback lost the Run address: %+v", task.Intents)
	}
	// A launch that ends before the injected bound cannot have waited it out.
	// This lower bound alone does not show that containment waited, because
	// setup inside the measured interval can cover it, and it cannot tell the
	// injected bound from a longer one.
	if elapsed < h.controlTimeout {
		t.Fatalf("launch ended before containment could wait its injected bound: took %v, injected %v", elapsed, h.controlTimeout)
	}
	// The bound's value: derive the containment context from the canceled
	// caller exactly as withStartedContainment does, and require its deadline
	// to be the injected bound after a clock reading taken on each side of the
	// call. Both readings bracket the deadline exactly, so load cannot fail
	// this check, and a helper that substitutes any other bound fails it at
	// once. It reads the helper, not the real containment context, so a bound
	// substituted only at a containment call site is not caught here.
	before := time.Now()
	containCtx, cancelContain := h.boundedVerifiedControl(context.WithoutCancel(ctx))
	after := time.Now()
	deadline, bounded := containCtx.Deadline()
	cancelContain()
	if !bounded || deadline.Before(before.Add(h.controlTimeout)) || deadline.After(after.Add(h.controlTimeout)) {
		t.Fatalf("containment bound is not the injected control timeout: deadline=%v bounded=%v, want between %v and %v", deadline, bounded, before.Add(h.controlTimeout), after.Add(h.controlTimeout))
	}
}
