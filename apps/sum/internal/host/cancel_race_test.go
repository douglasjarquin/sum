package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type cancelToolBackend struct {
	ready    chan struct{}
	canceled chan struct{}
	result   chan error
}

func (b *cancelToolBackend) Dispatch(ctx context.Context, a engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
	if _, err := emit(engine.Event{Kind: "session", Text: "session-1"}); err != nil {
		b.result <- err
		return engine.Outcome{}, err
	}
	close(b.ready)
	select {
	case <-b.canceled:
	case <-ctx.Done():
		return engine.Outcome{}, ctx.Err()
	}
	text, err := emit(engine.Event{Kind: "tool_call", ToolName: "lookup_memory", ToolCallID: "call-1", ToolInput: json.RawMessage(`{"name":"notes"}`)})
	if err == nil && text != `{"error":"tool call canceled"}` {
		err = engine.ErrUncertain
	}
	b.result <- err
	if err != nil {
		return engine.Outcome{}, err
	}
	return engine.Outcome{Status: "canceled"}, nil
}
func (b *cancelToolBackend) Cancel(context.Context, engine.Attempt) error {
	close(b.canceled)
	return nil
}
func (*cancelToolBackend) Reconcile(context.Context, engine.Attempt) (engine.Outcome, error) {
	return engine.Outcome{}, engine.ErrUncertain
}
func TestApprovedCancellationRefusesRacingToolWithoutUncertainty(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-cancel-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b := &cancelToolBackend{make(chan struct{}), make(chan struct{}), make(chan error, 1)}
	if err = h.ConfigureBackend(b); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	socket := filepath.Join(dir, "host.sock")
	sent, err := protocol.Call(ctx, socket, protocol.Request{Command: "send", Space: "work", RequestID: "send-1", Text: "Inspect the build"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "cancel-attempt", Space: "work", RequestID: "cancel-1", AttemptID: sent.Receipt.AttemptID}); err != nil {
		t.Fatal(err)
	}
	if err = <-b.result; err != nil {
		t.Fatal(err)
	}
	if _, err = h.store.LookupMemoryTool(ctx, "work", sent.Receipt.AttemptID, "call-1", "notes", "", ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("canceled tool refusal was not recorded: %v", err)
	}
	for {
		snapshot, e := h.store.Snapshot(ctx, "work")
		if e != nil {
			t.Fatal(e)
		}
		if snapshot.Attempts[0].State == "canceled" {
			break
		}
		if snapshot.Attempts[0].State == "uncertain" {
			t.Fatal("canceled tool made attempt uncertain")
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
		}
	}
}
