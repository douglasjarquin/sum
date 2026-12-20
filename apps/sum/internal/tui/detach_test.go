package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestCtrlCDetachesEvenWhileThePaletteIsOpen(t *testing.T) {
	m := model{input: newComposer(), width: 80, height: 24}
	next, _ := m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	m = next.(model)
	if !m.paletteOpen {
		t.Fatal("Ctrl+P did not open the palette")
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatalf("Ctrl+C was swallowed by the open palette: query=%q", next.(model).paletteQuery)
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("Ctrl+C in the palette did not detach")
	}
}
