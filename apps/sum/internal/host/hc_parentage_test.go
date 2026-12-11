package host

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestManagedRunSuppressesNotificationsForEveryParentage(t *testing.T) {
	for _, parentage := range []string{"no_parent", "qualified_parent", "outlive_parent"} {
		t.Run(parentage, func(t *testing.T) {
			dir, err := os.MkdirTemp("/tmp", "sum-parent-")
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
			requests := make(chan map[string]any, 1)
			go func() {
				c, e := listener.Accept()
				if e != nil {
					return
				}
				defer c.Close()
				dec, enc := json.NewDecoder(c), json.NewEncoder(c)
				var req struct {
					ID     int            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if dec.Decode(&req) != nil {
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run"}}})
				if dec.Decode(&req) != nil || req.Method != "terminal.run" {
					return
				}
				requests <- req.Params
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"address": "t7"}})
			}()
			spec := store.LaunchSpec{Argv: []string{"grok"}, Cwd: dir, Parentage: parentage, ParentAddress: "t1"}
			intent := store.WorkIntent{OriginalCoreID: "mock-core", OriginalCoreGeneration: 1, Name: "sum-aaaaaaaaaaaaaaaaaaaaaaaaaa", Ordinal: 1}
			if _, err = (realLauncher{}).boundLaunch(context.Background(), spec, intent, 1); err != nil {
				t.Fatal(err)
			}
			req := <-requests
			if value, ok := req["no_notify"].(bool); !ok || !value {
				t.Fatalf("%s Run does not suppress parent notifications", parentage)
			}
		})
	}
}
