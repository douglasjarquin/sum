package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestDevelopmentReload(t *testing.T) {
	key := tea.KeyPressMsg{Code: tea.KeyF5}
	m := model{input: newComposer()}
	if got, _ := m.handleKeyPress(key); got.reload {
		t.Fatal("ordinary session requested a rebuild")
	}
	m.development = true
	m.input.SetValue("draft")
	if got, cmd := m.handleKeyPress(key); got.reload || cmd != nil || got.input.Value() != "draft" || got.notice == "" {
		t.Fatal("reload failed to protect draft")
	}
	m.input.Reset()
	got, cmd := m.handleKeyPress(key)
	if !got.reload || cmd == nil {
		t.Fatal("missing reload")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("reload must exit the program")
	}
}
