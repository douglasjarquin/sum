package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedComposerRetryUsesSameRequest(t *testing.T) {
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
	input := newComposer()
	input.SetValue("Inspect the build")
	m := model{socket: filepath.Join(dir, "host.sock"), outbox: filepath.Join(dir, "outbox"), space: "work", input: input}
	next, send := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if send == nil || m.pending == nil {
		t.Fatal("send did not create a pending request")
	}
	id := m.pending.RequestID
	recovered, err := loadPending(m.outbox, "work")
	if err != nil || recovered == nil || recovered.RequestID != id {
		t.Fatalf("pending request was not recovered: %+v %v", recovered, err)
	}
	result := send().(response)
	if result.err != nil {
		t.Fatal(result.err)
	}
	// A lost reply leaves the pending request available for an identical retry.
	m.busy = false
	next, retry := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = next.(model)
	if retry == nil || m.pending.RequestID != id {
		t.Fatal("retry did not retain the request ID")
	}
	retried := retry().(response)
	if retried.err != nil {
		t.Fatal(retried.err)
	}
	if result.value.Receipt == nil || retried.value.Receipt == nil || *result.value.Receipt != *retried.value.Receipt {
		t.Fatal("retry returned a different receipt")
	}
	next, refresh := m.Update(retried)
	m = next.(model)
	if m.pending != nil || refresh == nil {
		t.Fatal("acknowledgement did not clear pending request")
	}
	loaded := refresh().(response)
	next, _ = m.Update(loaded)
	m = next.(model)
	if len(m.messages) != 1 || m.messages[0].Text != "Inspect the build" {
		t.Fatalf("history: %+v", m.messages)
	}
}

func TestReconnectSnapshotShowsIdleRetry(t *testing.T) {
	// Issue #431: after a restored snapshot, the visible Ctrl+R action must match an idle pending request.
	dir := t.TempDir()
	const id = "0123456789abcdef0123456789abcdef"
	req := protocol.Request{Command: "send", Space: "work", RequestID: id, Text: "Remember the disconnect"}
	if err := savePending(filepath.Join(dir, "outbox"), req); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadPending(filepath.Join(dir, "outbox"), "work")
	if err != nil || loaded == nil || loaded.RequestID != id {
		t.Fatalf("saved request = %+v %v", loaded, err)
	}
	input := newComposer()
	m := model{space: "work", outbox: filepath.Join(dir, "outbox"), input: input, pending: loaded, width: 80, height: 24}
	dialErr := errors.New("dial unix /tmp/suma/sum/runtime/host.sock: connect: connection refused")
	next, cmd := m.Update(response{err: dialErr, send: true, command: "send"})
	m = next.(model)
	if cmd != nil || m.notice != dialErr.Error() || m.pending == nil || m.pending.RequestID != id {
		t.Fatalf("send error did not keep the pending request: notice %q", m.notice)
	}
	rendered := strings.Join(strings.Fields(m.View().Content), " ")
	if strings.Count(rendered, dialErr.Error()) != 1 || strings.Count(rendered, "Ctrl+R retries the same request") != 1 || strings.Contains(rendered, "press ctrl+r") {
		t.Fatalf("send error and shortcut disagree: %q", rendered)
	}
	next, retry := m.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	m = next.(model)
	rendered = strings.Join(strings.Fields(m.View().Content), " ")
	if !m.busy || retry == nil || m.pending == nil || m.pending.RequestID != id || strings.Contains(rendered, "Ctrl+R") || !strings.Contains(rendered, "connection refused") {
		t.Fatalf("retry hint stayed visible while busy: %q", rendered)
	}
	m.busy = false
	next, cmd = answerRead(t, m, response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{
		ThreadID: 1, ThreadRevision: 2, Sequence: 1,
		Messages: []store.Message{{ID: 1, Text: "Remember the disconnect"}},
		Attempts: []store.Attempt{{ID: 1, MessageID: 1, State: "pending"}},
	}}})
	m = next.(model)
	if cmd != nil || m.pending == nil || m.pending.RequestID != id {
		t.Fatal("snapshot dropped the saved retry")
	}
	rendered = strings.Join(strings.Fields(m.View().Content), " ")
	if strings.Count(rendered, "Ctrl+R retries the same request") != 1 || strings.Contains(rendered, "Ctrl+R refresh") {
		t.Fatalf("restored snapshot hid the retry: %q", rendered)
	}
}

func TestIdleRetryStaysVisibleBesideBlockedActions(t *testing.T) {
	// A pending outbox can sit under an uncertain attempt or a Memory decision. Ctrl+R still retries that outbox; it does not continue the attempt or answer the decision.
	const id = "0123456789abcdef0123456789abcdef"
	pending := &protocol.Request{Command: "send", Space: "work", RequestID: id, Text: "Remember the disconnect"}
	uncertain := model{space: "work", width: 80, height: 24, pending: pending, notice: lostSendNotice, attempts: []store.Attempt{{ID: 7, State: "uncertain"}}}
	rendered := strings.Join(strings.Fields(uncertain.View().Content), " ")
	if !strings.Contains(rendered, "unknown outcome") || !strings.Contains(rendered, "Continuing may repeat external effects") || strings.Count(rendered, "Ctrl+R retries the same request") != 1 {
		t.Fatalf("uncertain view hid the retry: %q", rendered)
	}
	uncertain.input = newComposer()
	uncertain.input.SetValue("/attempt-continue 7")
	next, cmd := uncertain.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := next.(model); cmd != nil || got.pending.RequestID != id || got.input.Value() != "/attempt-continue 7" {
		t.Fatalf("/attempt-continue ran or lost its text while a pending request blocked it: draft=%q", got.input.Value())
	}
	decision := model{space: "work", width: 80, height: 24, pending: pending, decisions: []store.Decision{{ID: 1, Revision: 1, Name: "notes", Content: "Keep the review note"}}}
	rendered = strings.Join(strings.Fields(decision.View().Content), " ")
	if !strings.Contains(rendered, "Keep the review note") || !strings.Contains(rendered, "Ctrl+Y accepts") || strings.Count(rendered, "Ctrl+R retries the same request") != 1 {
		t.Fatalf("decision view hid the retry: %q", rendered)
	}
	next, cmd = decision.Update(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl})
	if cmd != nil || next.(model).pending.RequestID != id {
		t.Fatal("Ctrl+Y answered a decision while a pending request blocked it")
	}
	compact := model{space: "work", width: 40, height: 8, pending: pending, decisions: []store.Decision{{ID: 1, Revision: 1, Name: "notes", Content: "Keep the review note"}}}
	next, cmd = compact.Update(response{err: errors.New("dial unix /tmp/suma/sum/runtime/host.sock: connect: connection refused"), send: true, command: "send"})
	compact = next.(model)
	if cmd != nil {
		t.Fatal("send error started another command")
	}
	content := compact.View().Content
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(lines) > compact.height {
		t.Fatalf("decision view is %d rows on an %d-row screen", len(lines), compact.height)
	}
	for _, line := range lines {
		if lipgloss.Width(line) > compact.width-1 {
			t.Fatalf("decision row wider than the screen: %q", line)
		}
	}
	rendered = strings.Join(strings.Fields(content), " ")
	if !strings.Contains(rendered, "Keep the review note") || !strings.Contains(rendered, "Ctrl+Y accepts") || !strings.Contains(rendered, "dial unix") || strings.Count(rendered, "Ctrl+R retries the same request") != 1 {
		t.Fatalf("compact decision hid the retry: %q", rendered)
	}
}
