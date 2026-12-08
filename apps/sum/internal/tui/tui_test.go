package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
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
	input := textinput.New()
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
	input := textinput.New()
	m := model{space: "work", outbox: filepath.Join(dir, "outbox"), input: input, pending: loaded, width: 80, height: 24}
	next, cmd := m.Update(response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{
		ThreadID: 1, ThreadRevision: 2, Sequence: 1,
		Messages: []store.Message{{ID: 1, Text: "Remember the disconnect"}},
		Attempts: []store.Attempt{{ID: 1, MessageID: 1, State: "pending"}},
	}}})
	m = next.(model)
	if cmd != nil {
		t.Fatal("snapshot started another command")
	}
	if m.pending == nil || m.pending.RequestID != id {
		t.Fatal("snapshot dropped the saved retry")
	}
	rendered := strings.Join(strings.Fields(m.View().Content), " ")
	if !strings.Contains(rendered, "Ctrl+R retries the same request") || strings.Contains(rendered, "Ctrl+R refresh") {
		t.Fatalf("idle retry hint missing: %q", rendered)
	}
	m.busy = true
	rendered = strings.Join(strings.Fields(m.View().Content), " ")
	if strings.Contains(rendered, "retries the same request") || !strings.Contains(rendered, "Ctrl+R refresh") {
		t.Fatalf("in-flight view offered a retry: %q", rendered)
	}
}
