package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedInvalidToolArgumentsReceiveDurableRefusal(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx := context.Background()
	sent, err := h.store.Send(ctx, "work", "send-1", "Look up my preference")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.store.BeginDispatch(ctx, sent.AttemptID, "turn-1"); err != nil {
		t.Fatal(err)
	}
	attempt := engine.Attempt{ID: sent.AttemptID, Space: "work"}
	event := engine.Event{ToolCallID: "call-invalid", ToolName: "lookup_memory", ToolInput: json.RawMessage(`{"name":42}`)}
	result, err := h.handleTool(ctx, attempt, event)
	if err != nil || result != `{"error":"tool is not allowed"}` {
		t.Fatalf("refusal: %q %v", result, err)
	}
	again, err := h.handleTool(ctx, attempt, event)
	if err != nil || again != result {
		t.Fatalf("retry: %q %v", again, err)
	}
	event.ToolInput = json.RawMessage(`{"name":false}`)
	if _, err = h.handleTool(ctx, attempt, event); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("changed call reused receipt: %v", err)
	}
}
