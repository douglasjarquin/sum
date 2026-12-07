package tui

import (
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"context"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedTerminalSavesAndOpensResultView(t *testing.T) {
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
	_, err = protocol.Call(context.Background(), socket, protocol.Request{Command: "add-result", Space: "work", RequestID: "result-1", Kind: "markdown", Text: "# Findings", Origin: "thread:1"})
	if err != nil {
		t.Fatal(err)
	}
	input := textinput.New()
	input.SetValue("/view-save reports markdown")
	m := model{socket: socket, outbox: filepath.Join(dir, "outbox"), space: "work", input: input}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatal("view save did not start")
	}
	result := cmd().(response)
	if result.err != nil {
		t.Fatal(result.err)
	}
	next, _ = m.Update(result)
	m = next.(model)
	m.input.SetValue("/view-open reports")
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatal("view open did not start")
	}
	result = cmd().(response)
	if result.err != nil {
		t.Fatal(result.err)
	}
	next, _ = m.Update(result)
	m = next.(model)
	if m.view == nil || m.view.Name != "reports" || len(m.results) != 1 || m.results[0].Content != "# Findings" {
		t.Fatalf("view: %+v results: %+v", m.view, m.results)
	}
}
