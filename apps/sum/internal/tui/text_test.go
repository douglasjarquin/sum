package tui

import (
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
	"strings"
	"testing"
)

func TestApprovedThreadHistoryDoesNotExecuteTerminalControls(t *testing.T) {
	m := model{space: "work", messages: []store.Message{{ID: 1, Text: "Build failed\x1b[2JReview logs"}}}
	content := m.View().Content
	if strings.Contains(content, "\x1b[2J") || !strings.Contains(content, `\u001B[2J`) {
		t.Fatalf("unsafe rendered history: %q", content)
	}
}
