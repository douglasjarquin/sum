package tui

import (
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func ctrlKey(code rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: code, Mod: tea.ModCtrl} }

func runeKey(code rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: code, Text: string(code)} }

func flatView(m model) string { return strings.Join(strings.Fields(m.View().Content), " ") }

func uncertainDraftModel(t *testing.T, draft string) model {
	t.Helper()
	input := newComposer()
	input.SetValue(draft)
	return model{input: input, outbox: filepath.Join(t.TempDir(), "outbox"), space: "work", width: 80, height: 24, surface: "Thread", replyTarget: threadReplyTarget(),
		messages: []store.Message{{ID: 1, Text: "Inspect the build"}},
		attempts: []store.Attempt{{ID: 7, MessageID: 1, State: "uncertain"}}}
}

func TestCtrlEOpensTheEditorAndKeepsTheDraftWhileAnAttemptIsUncertain(t *testing.T) {
	script := writeEditorScript(t, "for file do :; done\nprintf 'edited draft' > \"$file\"\n")
	configureTestEditor(t, script)
	m := uncertainDraftModel(t, "half-written reply")
	next, editor := m.Update(ctrlKey('e'))
	m = next.(model)
	if m.pending != nil {
		t.Fatalf("Ctrl+E started %q instead of opening the editor", m.pending.Command)
	}
	if m.input.Value() != "half-written reply" {
		t.Fatalf("Ctrl+E discarded the draft: %q", m.input.Value())
	}
	if editor == nil {
		t.Fatalf("Ctrl+E did not open the editor: %s", m.notice)
	}
	final := runEditorProgram(t, m, editor)
	if final.input.Value() != "edited draft" || final.pending != nil {
		t.Fatalf("editor round trip draft=%q pending=%+v", final.input.Value(), final.pending)
	}
}

func TestCtrlEInsideThePaletteNeitherEditsNorContinues(t *testing.T) {
	script := writeEditorScript(t, "for file do :; done\nprintf 'edited draft' > \"$file\"\n")
	configureTestEditor(t, script)
	m := uncertainDraftModel(t, "draft")
	next, _ := m.Update(ctrlKey('p'))
	m = next.(model)
	next, cmd := m.Update(ctrlKey('e'))
	m = next.(model)
	if cmd != nil || !m.paletteOpen || m.paletteQuery != "" || m.pending != nil || m.input.Value() != "draft" {
		t.Fatalf("Ctrl+E acted inside the palette: open=%v query=%q pending=%+v draft=%q", m.paletteOpen, m.paletteQuery, m.pending, m.input.Value())
	}
}

func TestCancelAttemptKeepsTheDraft(t *testing.T) {
	m := uncertainDraftModel(t, "half-written reply")
	m.attempts = []store.Attempt{{ID: 9, MessageID: 1, State: "dispatching"}}
	next, cmd := m.Update(ctrlKey('x'))
	m = next.(model)
	if cmd == nil || m.pending == nil || m.pending.Command != "cancel-attempt" || m.pending.AttemptID != 9 {
		t.Fatalf("Ctrl+X did not request cancellation: %+v", m.pending)
	}
	if m.input.Value() != "half-written reply" {
		t.Fatalf("Ctrl+X discarded the draft: %q", m.input.Value())
	}
}

func TestPrepareCloseRefusesToReplaceADraft(t *testing.T) {
	m := model{input: newComposer(), board: d2Board(), selectedTaskID: 1, surface: "Tasks", bodyFocus: true, width: 80, height: 24}
	m.input.SetValue("unfinished thread draft")
	next, cmd := m.Update(runeKey('c'))
	m = next.(model)
	if cmd != nil || m.input.Value() != "unfinished thread draft" || !strings.Contains(m.notice, "draft") {
		t.Fatalf("close preparation replaced the draft: draft=%q notice=%q", m.input.Value(), m.notice)
	}
}
