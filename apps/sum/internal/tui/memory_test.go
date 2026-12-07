package tui

import (
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedTerminalMemoryProposalAndAcceptance(t *testing.T) {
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
	input := textinput.New()
	input.SetValue(`/memory-propose {"name":"preferences","content":"Prefer concise summaries","revision":0}`)
	m := model{socket: filepath.Join(dir, "host.sock"), outbox: filepath.Join(dir, "outbox"), space: "work", input: input, width: 80, height: 24}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil {
		t.Fatal("proposal did not start")
	}
	result := cmd().(response)
	if result.err != nil {
		t.Fatal(result.err)
	}
	next, cmd = m.Update(result)
	m = next.(model)
	if cmd == nil {
		t.Fatal("proposal did not refresh")
	}
	snapshot := cmd().(response)
	next, _ = m.Update(snapshot)
	m = next.(model)
	if len(m.decisions) != 1 {
		t.Fatalf("decisions: %+v", m.decisions)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	m = next.(model)
	if cmd == nil {
		t.Fatal("decision did not start")
	}
	result = cmd().(response)
	if result.err != nil {
		t.Fatal(result.err)
	}
	next, cmd = m.Update(result)
	m = next.(model)
	if cmd == nil {
		t.Fatal("acceptance did not refresh")
	}
	snapshot = cmd().(response)
	next, _ = m.Update(snapshot)
	m = next.(model)
	if len(m.decisions) != 0 || len(m.memory) != 1 || m.memory[0].Content != "Prefer concise summaries" || m.memory[0].Revision != 1 {
		t.Fatalf("memory: %+v", m.memory)
	}
}
