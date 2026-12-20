package host

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type mockLaunchAuthority struct{}

func (mockLaunchAuthority) VerifyLaunch(_ context.Context, _ store.WorkTask, _ hcclient.CoreIdentity) (launchAuthority, error) {
	return launchAuthority{Core: hcclient.CoreIdentity{ID: "mock-core", Generation: 1}, Host: "mock-host", Account: "mock-account"}, nil
}

func TestApprovedLostRunReplyKeepsOriginalCoreAcrossHostReopen(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-hc-")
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
	t.Setenv("HC_SOCKET", "")
	configHome := filepath.Join(dir, "config")
	t.Setenv("XDG_CONFIG_HOME", configHome)
	configFile := filepath.Join(configHome, "herdr-core", "config.toml")
	if err = os.MkdirAll(filepath.Dir(configFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(configFile, []byte("socket = '"+socket+"'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runs := make(chan string, 2)
	go func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer conn.Close()
				dec := json.NewDecoder(conn)
				enc := json.NewEncoder(conn)
				var req struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				if dec.Decode(&req) != nil || req.Method != "hello" {
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run", "terminal.get"}}})
				if dec.Decode(&req) != nil {
					return
				}
				if req.Method == "terminal.run" {
					reader, e := store.Open(filepath.Join(dir, "runtime", "state.sqlite"))
					if e != nil {
						runs <- "cannot open store"
						return
					}
					seen, e := reader.InspectTask(context.Background(), "work", 1, 1700000000000)
					_ = reader.Close()
					if e != nil || len(seen.Intents) != 1 || seen.Intents[0].OriginalCoreID != "mock-core" || seen.Intents[0].OriginalCoreGeneration != 1 || seen.Intents[0].OriginalHost != "mock-host" || seen.Intents[0].OriginalAccount != "mock-account" {
						runs <- "missing pre-dispatch binding"
						return
					}
					runs <- "bound"
					return
				}
			}()
		}
	}()
	runtime := filepath.Join(dir, "runtime")
	h, err := Open(runtime)
	if err != nil {
		t.Fatal(err)
	}
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	h.launchAuthority = mockLaunchAuthority{}
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create", "Lost launch", "on-request", now)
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
	req := protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: cwd}
	_, err = h.launchWorker(ctx, req, now, "")
	if err == nil {
		t.Fatal("lost Run reply was accepted")
	}
	select {
	case got := <-runs:
		if got != "bound" {
			t.Fatalf("Run preceded its identity binding: %s", got)
		}
	default:
		t.Fatal("the mock did not receive a Run")
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	h, err = Open(runtime)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetHelper(filepath.Join(dir, "missing-helper"), "", "")
	task, err = h.store.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Intents[0].OriginalCoreID != "mock-core" || task.Intents[0].OriginalCoreGeneration != 1 || task.Intents[0].State != "ambiguous" {
		t.Fatalf("lost reply not kept: %+v", task.Intents)
	}
	if _, err = h.launchWorker(ctx, req, now, ""); err == nil {
		t.Fatal("replacement launch was accepted")
	}
	select {
	case <-runs:
		t.Fatal("lost Run was repeated")
	default:
	}
}
