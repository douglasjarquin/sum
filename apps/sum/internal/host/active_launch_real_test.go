package host

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

type countLiveReconcile struct {
	delegate route.Invoker
	live     int
}

func (c *countLiveReconcile) Invoke(ctx context.Context, checkout, target string, timeout time.Duration, args []string) (route.Envelope, error) {
	if len(args) > 0 && args[0] == "reconcile" && containsArg(args, "live") {
		c.live++
	}
	return c.delegate.Invoke(ctx, checkout, target, timeout, args)
}
func TestApprovedSuccessfulLaunchDoesNotReconcileConfirmedActiveReceipt(t *testing.T) {
	repo, _, dir, checkout, namespace, receiptID, listener := sharedNonstartFixture(t)
	var mu sync.Mutex
	var launch map[string]any
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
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
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"generation": 1, "version": "0.1.17", "core": map[string]any{"id": "mock-core"}, "methods": []string{"terminal.run", "terminal.get"}}})
				if dec.Decode(&req) != nil {
					return
				}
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
					result = map[string]any{"address": "t7", "name": launch["name"], "cwd": launch["cwd"], "argv": []string{"grok"}, "labels": launch["labels"], "state": "live", "status": "idle", "template": "pin"}
				default:
					return
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
			}(c)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h, task, _, now := sharedNonstartHost(t, ctx, repo, dir, checkout, namespace, receiptID, mockLaunchAuthority{})
	defer h.Close()
	invoker := &countLiveReconcile{delegate: route.DiscoverInvoker{Root: repo}}
	h.SetRoutes(invoker)
	result, err := h.launchWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: checkout, Coordination: namespace}, now, "")
	if err != nil {
		seen, inspectErr := h.store.InspectTask(ctx, "work", task.ID, now)
		t.Fatalf("launch failed: %v; persisted task: %+v; inspect: %v", err, seen, inspectErr)
	}
	if result.Writer == nil || !result.Writer.Claimed {
		t.Fatal("worker was not published")
	}
	if invoker.live != 0 {
		t.Fatalf("confirmed active receipt was reconciled again: %d", invoker.live)
	}
}
