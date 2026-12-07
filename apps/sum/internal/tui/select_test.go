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

func TestApprovedKeyboardSpaceSelection(t *testing.T) {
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
	for _, space := range []string{"work", "home"} {
		if _, err = protocol.Call(context.Background(), socket, protocol.Request{Command: "send", Space: space, RequestID: "first", Text: "Plan the day"}); err != nil {
			t.Fatal(err)
		}
	}
	m := selector{socket: socket}
	loaded := m.Init()().(spacesResponse)
	next, _ := m.Update(loaded)
	m = next.(selector)
	if len(m.names) != 2 || m.names[0] != "home" || m.names[1] != "work" {
		t.Fatalf("spaces: %+v", m.names)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = next.(selector)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(selector)
	if m.selected != "work" || cmd == nil {
		t.Fatalf("selected: %q", m.selected)
	}
}
