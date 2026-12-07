package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"strings"
	"testing"
)

func TestApprovedMemoryAnswerRequiresVisibleDecision(t *testing.T) {
	m := model{space: "work", width: 40, height: 8, decisions: []store.Decision{{ID: 1, Revision: 1, Name: "preference", Content: strings.Repeat("detailed summary ", 20)}}}
	if len(m.decisionPages()) < 2 {
		t.Fatal("long decision did not produce multiple pages")
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	if cmd != nil {
		t.Fatal("accepted before last page")
	}
	for m.decisionPage+1 < len(m.decisionPages()) {
		next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		m = next.(model)
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	if cmd == nil || !next.(model).busy {
		t.Fatal("fully paged decision did not request acceptance")
	}
	m.decisions[0].Content = "hidden\x1b[2Jcontent"
	text := strings.Join(m.decisionPages(), "\n")
	if strings.Contains(text, "\x1b") || !strings.Contains(text, `\x1b`) {
		t.Fatalf("terminal control was not escaped: %q", text)
	}
}
