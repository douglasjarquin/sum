package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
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

func TestContinuationIsAConfirmedActionThatKeepsTheDraft(t *testing.T) {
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
	sent, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "send", Space: "work", RequestID: "send-1", Text: "Inspect the build"})
	if err != nil {
		t.Fatal(err)
	}
	id := sent.Receipt.AttemptID
	m := uncertainDraftModel(t, "half-written reply")
	m.socket = socket
	m.attempts = []store.Attempt{{ID: id, MessageID: 1, State: "uncertain"}}
	m.surface = "Tasks"

	next, cmd := m.Update(ctrlKey('g'))
	m = next.(model)
	if cmd != nil || m.pending != nil {
		t.Fatal("the continuation key acted without confirmation")
	}
	rendered := flatView(m)
	if m.surface != "Thread" || !strings.Contains(rendered, "Continue attempt #") || !strings.Contains(rendered, "y confirms") || !strings.Contains(rendered, "Continuing may repeat external effects") {
		t.Fatalf("confirmation prompt not shown in Thread: surface=%s view=%q", m.surface, rendered)
	}

	next, cmd = m.Update(runeKey('n'))
	m = next.(model)
	if cmd != nil || m.pending != nil || m.input.Value() != "half-written reply" {
		t.Fatalf("declining continued or changed the draft: pending=%+v draft=%q", m.pending, m.input.Value())
	}
	if rendered := flatView(m); strings.Contains(rendered, "y confirms") || !strings.Contains(rendered, "unknown outcome") {
		t.Fatalf("declining hid the uncertainty or kept the prompt: %q", rendered)
	}

	next, _ = m.Update(ctrlKey('g'))
	m = next.(model)
	next, cmd = m.Update(runeKey('h'))
	m = next.(model)
	if cmd != nil || m.pending != nil || m.input.Value() != "half-written reply" || strings.Contains(flatView(m), "y confirms") {
		t.Fatalf("an unrelated key confirmed, typed into the draft, or left the prompt: draft=%q", m.input.Value())
	}

	next, _ = m.Update(ctrlKey('g'))
	m = next.(model)
	next, cmd = m.Update(runeKey('y'))
	m = next.(model)
	if cmd == nil || m.pending == nil || m.pending.Command != "continue-attempt" || m.pending.AttemptID != id {
		t.Fatalf("confirmed continuation did not create its request: %+v", m.pending)
	}
	if m.input.Value() != "half-written reply" {
		t.Fatalf("confirmed continuation discarded the draft: %q", m.input.Value())
	}
	next, _ = m.Update(cmd())
	m = next.(model)
	if m.pending != nil || m.input.Value() != "half-written reply" {
		t.Fatalf("host acknowledgement lost the draft or kept the outbox: pending=%+v draft=%q notice=%q", m.pending, m.input.Value(), m.notice)
	}
}

func TestContinuationConfirmationRechecksTheAttempt(t *testing.T) {
	m := uncertainDraftModel(t, "draft")
	next, _ := m.Update(ctrlKey('g'))
	m = next.(model)
	m.attempts = []store.Attempt{{ID: 7, MessageID: 1, State: "uncertain"}, {ID: 8, MessageID: 1, ParentAttemptID: 7, State: "completed"}}
	next, cmd := m.Update(runeKey('y'))
	m = next.(model)
	if cmd != nil || m.pending != nil {
		t.Fatal("confirmation continued an attempt that is no longer continuable")
	}
	if !strings.Contains(m.notice, "no longer") || m.input.Value() != "draft" {
		t.Fatalf("stale confirmation notice=%q draft=%q", m.notice, m.input.Value())
	}
}

func TestContinuationKeyStaysBlockedWhereContinuationIsRefused(t *testing.T) {
	for name, m := range map[string]model{
		"compact": func() model { m := uncertainDraftModel(t, "draft"); m.width = 60; return m }(),
		"decision": func() model {
			m := uncertainDraftModel(t, "draft")
			m.decisions = []store.Decision{{ID: 1, Revision: 1, Name: "n"}}
			return m
		}(),
		"busy": func() model { m := uncertainDraftModel(t, "draft"); m.busy = true; return m }(),
		"none": func() model { m := uncertainDraftModel(t, "draft"); m.attempts = nil; return m }(),
	} {
		next, cmd := m.Update(ctrlKey('g'))
		got := next.(model)
		if cmd != nil || got.pending != nil || strings.Contains(flatView(got), "y confirms") || got.input.Value() != "draft" {
			t.Fatalf("%s: continuation key armed or acted: notice=%q", name, got.notice)
		}
	}
}

func TestPaletteOffersConfirmedContinuationOnlyForAnUncertainAttempt(t *testing.T) {
	m := uncertainDraftModel(t, "draft")
	var found *paletteAction
	for _, action := range m.paletteActions() {
		if action.id == "attempt.continue" {
			found = &action
		}
	}
	if found == nil || !strings.Contains(found.title, "#7") {
		t.Fatal("palette does not offer continuation of the uncertain attempt")
	}
	next, cmd := found.run(m)
	if cmd != nil || next.pending != nil || !strings.Contains(flatView(next), "y confirms") {
		t.Fatal("palette continuation skipped confirmation")
	}
	editor := false
	for _, action := range m.paletteActions() {
		editor = editor || action.id == "editor"
	}
	if !editor {
		t.Fatal("palette lost the editor action")
	}
	m.attempts = nil
	for _, action := range m.paletteActions() {
		if action.id == "attempt.continue" {
			t.Fatal("palette offered continuation without an uncertain attempt")
		}
	}
}

func TestHintsNameTheContinuationKeyAndKeepCtrlEForTheEditor(t *testing.T) {
	m := uncertainDraftModel(t, "draft")
	rendered := flatView(m)
	if !strings.Contains(rendered, "Ctrl+G continues after confirmation") || strings.Contains(rendered, "Ctrl+E continues") {
		t.Fatalf("uncertain attempt hint: %q", rendered)
	}
	m.help = true
	rendered = flatView(m)
	if !strings.Contains(rendered, "Ctrl+E editor") || !strings.Contains(rendered, "Ctrl+G continue uncertain attempt") {
		t.Fatalf("help keys: %q", rendered)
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
