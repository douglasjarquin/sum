package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"strings"
	"testing"
)

func TestApprovedHistoryCanBeScrolledWithinResizedTerminal(t *testing.T) {
	m := model{space: "work", width: 45, height: 12, messages: []store.Message{{ID: 1, Text: "Earliest investigation"}, {ID: 2, Text: strings.Repeat("Build detail ", 20)}, {ID: 3, Text: "Latest investigation"}}}
	bottom := m.View().Content
	if strings.Count(bottom, "\n") >= 12 || !strings.Contains(bottom, "Latest investigation") || !strings.Contains(bottom, "Enter send") {
		t.Fatalf("bottom view: %q", bottom)
	}
	for i := 0; i < 10; i++ {
		next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
		m = next.(model)
	}
	top := m.View().Content
	if strings.Count(top, "\n") >= 12 || !strings.Contains(top, "Earliest investigation") || !strings.Contains(top, "Enter send") {
		t.Fatalf("top view: %q", top)
	}
}
