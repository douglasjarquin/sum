package host

import (
	"os"
	"testing"
	"time"
)

func openRoutineLifecycleHost(t *testing.T) *Host {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-routine-lifecycle-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if h.routineService == nil {
		t.Fatal("host opened without a routine service")
	}
	return h
}

func routineSchedulerStarted(h *Host) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.routineStarted
}

func serveUntilReturn(t *testing.T, h *Host) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve after close: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("serve did not return after close")
	}
}

func TestCloseBeforeServeStartsNoRoutineScheduler(t *testing.T) {
	t.Parallel()
	h := openRoutineLifecycleHost(t)
	if err := h.Close(); err != nil {
		t.Fatalf("close before serve: %v", err)
	}
	serveUntilReturn(t, h)
	if routineSchedulerStarted(h) {
		t.Fatal("routine scheduler started after close released the store")
	}
}

func TestCloseJoinsRoutineSchedulerRegisteredBeforeIt(t *testing.T) {
	t.Parallel()
	h := openRoutineLifecycleHost(t)
	h.startRoutineService()
	if !routineSchedulerStarted(h) {
		t.Fatal("routine scheduler was not registered before close")
	}
	closed := make(chan error, 1)
	go func() { closed <- h.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("close with registered routine scheduler: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close did not join the registered routine scheduler")
	}
	serveUntilReturn(t, h)
}

func TestConcurrentServeAndCloseNeverRegistersSchedulerAfterClosing(t *testing.T) {
	t.Parallel()
	h := openRoutineLifecycleHost(t)
	start := make(chan struct{})
	served := make(chan error, 1)
	closed := make(chan error, 1)
	go func() { <-start; served <- h.Serve() }()
	go func() { <-start; closed <- h.Close() }()
	close(start)
	deadline := time.After(2 * time.Second)
	for range 2 {
		select {
		case err := <-closed:
			if err != nil {
				t.Fatalf("close concurrent with serve: %v", err)
			}
		case err := <-served:
			if err != nil {
				t.Fatalf("serve concurrent with close: %v", err)
			}
		case <-deadline:
			t.Fatal("concurrent serve and close did not both return")
		}
	}
	startedBeforeClose := routineSchedulerStarted(h)
	h.startRoutineService()
	if !startedBeforeClose && routineSchedulerStarted(h) {
		t.Fatal("routine scheduler registered after concurrent close")
	}
}
