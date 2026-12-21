package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type scriptedBackend struct {
	run func(context.Context, engine.Attempt, func(engine.Event) (string, error)) (engine.Outcome, error)
}

func (b scriptedBackend) Dispatch(ctx context.Context, a engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
	return b.run(ctx, a, emit)
}
func (scriptedBackend) Cancel(context.Context, engine.Attempt) error { return engine.ErrUncertain }
func (scriptedBackend) Reconcile(context.Context, engine.Attempt) (engine.Outcome, error) {
	return engine.Outcome{}, engine.ErrUncertain
}

func TestApprovedDispatchCommitsBeforeInferenceAndPersistsToolDecision(t *testing.T) {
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
	done := make(chan error, 1)
	emitted := make(chan error, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }); _ = h.Close() })
	backend := scriptedBackend{run: func(ctx context.Context, a engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
		snapshot, e := h.store.Snapshot(ctx, a.Space)
		if e != nil || len(snapshot.Messages) != 1 || len(snapshot.Attempts) != 1 || snapshot.Attempts[0].State != "dispatching" {
			emitted <- errors.New("dispatch began before durable commit")
			return engine.Outcome{}, engine.ErrUncertain
		}
		if _, e = emit(engine.Event{Kind: "session", Text: "session-1"}); e != nil {
			emitted <- e
			return engine.Outcome{}, engine.ErrUncertain
		}
		snapshot, e = h.store.Snapshot(ctx, a.Space)
		if e != nil || snapshot.Attempts[0].BackendRef != "session-1" {
			emitted <- errors.New("backend session was not committed")
			return engine.Outcome{}, engine.ErrUncertain
		}
		result, e := emit(engine.Event{Kind: "tool_call", ToolName: "propose_memory", ToolCallID: "call-1", ToolInput: json.RawMessage(`{"name":"preferences","content":"Use concise summaries","revision":0}`)})
		if e == nil {
			var d store.Decision
			e = json.Unmarshal([]byte(result), &d)
			if e == nil && (d.ID == 0 || d.State != "pending") {
				e = errors.New("tool did not return a pending decision")
			}
		}
		if e == nil {
			_, e = emit(engine.Event{Kind: "delta", Text: "I proposed your preference."})
		}
		emitted <- e
		<-release
		return engine.Outcome{Status: "completed"}, e
	}}
	if err = h.ConfigureBackend(backend); err != nil {
		t.Fatal(err)
	}
	go func() { done <- h.Serve() }()
	socket := filepath.Join(dir, "host.sock")
	if _, err = protocol.Call(context.Background(), socket, protocol.Request{Command: "send", Space: "work", RequestID: "send-1", Text: "Remember my preference"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-emitted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("backend did not emit")
	}
	snapshot, err := h.store.Snapshot(context.Background(), "work")
	if err != nil || len(snapshot.Decisions) != 1 || len(snapshot.Memory) != 0 || snapshot.Attempts[0].Text != "I proposed your preference." {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	releaseOnce.Do(func() { close(release) })
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
	reopened, err := store.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	snapshot, err = reopened.Snapshot(context.Background(), "work")
	if err != nil || len(snapshot.Attempts) != 1 || snapshot.Attempts[0].State != "completed" {
		t.Fatalf("finished snapshot: %+v %v", snapshot, err)
	}
}
