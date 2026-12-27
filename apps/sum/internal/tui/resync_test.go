package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedSecondClientResynchronizes(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	socket := filepath.Join(dir, "host.sock")
	m := model{socket: socket, space: "work"}
	m, read := m.snapshot()
	initial := read().(response)
	next, _ := m.Update(initial)
	m = next.(model)
	_, err = protocol.Call(context.Background(), socket, protocol.Request{Command: "send", Space: "work", RequestID: "send-1", Text: "Inspect the build"})
	if err != nil {
		t.Fatal(err)
	}
	polled := m.poll()().(pollResponse)
	if polled.err != nil {
		t.Fatal(polled.err)
	}
	next, cmd := m.Update(polled)
	m = next.(model)
	if cmd == nil {
		t.Fatal("update did not request a snapshot")
	}
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatal("resynchronization did not schedule commands")
	}
	if len(batch) != 2 {
		t.Fatalf("scheduled %d commands", len(batch))
	}
	fresh, ok := batch[0]().(response)
	if !ok {
		t.Fatal("resynchronization did not request a snapshot")
	}
	next, _ = m.Update(fresh)
	m = next.(model)
	if m.sequence != 1 || len(m.messages) != 1 || m.messages[0].Text != "Inspect the build" {
		t.Fatalf("resynchronized model: %+v", m)
	}
}
