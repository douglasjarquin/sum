package host

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type cancelBackend struct {
	started  chan struct{}
	cancel   chan struct{}
	finished chan struct{}
	once     sync.Once
}

func (b *cancelBackend) Dispatch(ctx context.Context, a engine.Attempt, emit func(engine.Event) (string, error)) (engine.Outcome, error) {
	defer close(b.finished)
	close(b.started)
	select {
	case <-b.cancel:
		return engine.Outcome{Status: "canceled"}, nil
	case <-ctx.Done():
		return engine.Outcome{}, engine.ErrUncertain
	}
}
func (b *cancelBackend) Cancel(context.Context, engine.Attempt) error {
	b.once.Do(func() { close(b.cancel) })
	return nil
}
func (*cancelBackend) Reconcile(context.Context, engine.Attempt) (engine.Outcome, error) {
	return engine.Outcome{}, engine.ErrUncertain
}

func TestApprovedCancellationReachesActiveBackend(t *testing.T) {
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
	b := &cancelBackend{started: make(chan struct{}), cancel: make(chan struct{}), finished: make(chan struct{})}
	if err = h.ConfigureBackend(b); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	t.Cleanup(func() { b.once.Do(func() { close(b.cancel) }); _ = h.Close() })
	socket := filepath.Join(dir, "host.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sent, err := protocol.Call(ctx, socket, protocol.Request{Command: "send", Space: "work", RequestID: "send-1", Text: "Inspect the build"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.started:
	case <-ctx.Done():
		t.Fatal("backend did not start")
	}
	result, err := protocol.Call(ctx, socket, protocol.Request{Command: "cancel-attempt", Space: "work", RequestID: "cancel-1", AttemptID: sent.Receipt.AttemptID})
	if err != nil || result.AttemptState != "cancel_requested" {
		t.Fatalf("cancel: %+v %v", result, err)
	}
	select {
	case <-b.finished:
	case <-ctx.Done():
		t.Fatal("backend did not receive cancellation")
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
	reopened, err := store.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	snapshot, err := reopened.Snapshot(context.Background(), "work")
	if err != nil || len(snapshot.Attempts) != 1 || snapshot.Attempts[0].State != "canceled" {
		t.Fatalf("attempt: %+v %v", snapshot, err)
	}
}

func TestApprovedUnknownBackendOutcomeIsNotAutomaticallyReplayed(t *testing.T) {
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
	calls := make(chan int64, 2)
	backend := scriptedBackend{run: func(ctx context.Context, a engine.Attempt, _ func(engine.Event) (string, error)) (engine.Outcome, error) {
		select {
		case calls <- a.ID:
		case <-ctx.Done():
			return engine.Outcome{}, engine.ErrUncertain
		}
		return engine.Outcome{}, engine.ErrUncertain
	}}
	if err = h.ConfigureBackend(backend); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	t.Cleanup(func() { _ = h.Close() })
	socket := filepath.Join(dir, "host.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, err := protocol.Call(ctx, socket, protocol.Request{Command: "send", Space: "one", RequestID: "send-1", Text: "Inspect the build"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-calls:
		if id != first.Receipt.AttemptID {
			t.Fatalf("first dispatch: %d", id)
		}
	case <-ctx.Done():
		t.Fatal("first dispatch did not start")
	}
	second, err := protocol.Call(ctx, socket, protocol.Request{Command: "send", Space: "two", RequestID: "send-2", Text: "Review the tests"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-calls:
		if id != second.Receipt.AttemptID {
			t.Fatalf("uncertain attempt was replayed: %d", id)
		}
	case <-ctx.Done():
		t.Fatal("second dispatch did not start")
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
	reopened, err := store.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, space := range []string{"one", "two"} {
		snapshot, err := reopened.Snapshot(context.Background(), space)
		if err != nil || len(snapshot.Attempts) != 1 || snapshot.Attempts[0].State != "uncertain" {
			t.Fatalf("%s: %+v %v", space, snapshot, err)
		}
	}
}
