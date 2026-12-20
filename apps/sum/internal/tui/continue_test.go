package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedContinuationRequiresExplicitControl(t *testing.T) {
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
	ctx := context.Background()
	sent, err := protocol.Call(ctx, socket, protocol.Request{Command: "send", Space: "work", RequestID: "send-1", Text: "Inspect the build"})
	if err != nil {
		t.Fatal(err)
	}
	m := model{socket: socket, outbox: filepath.Join(dir, "outbox"), space: "work", width: 80, height: 24, attempts: []store.Attempt{{ID: sent.Receipt.AttemptID, State: "uncertain"}}}
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("enter unexpectedly continued the attempt")
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	m = next.(model)
	if m.pending != nil {
		t.Fatal("the continuation key continued without confirmation")
	}
	onlyShowsQuestion(t, cmd)
	m = deliver(t, m, cmd)
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = next.(model)
	if cmd == nil || m.pending == nil || m.pending.Command != "continue-attempt" || m.pending.AttemptID != sent.Receipt.AttemptID {
		t.Fatal("explicit continuation did not create its request")
	}
}
