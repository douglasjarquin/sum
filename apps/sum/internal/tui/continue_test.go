package tui

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// uncertainHost starts a real host whose space "work" holds one genuinely uncertain attempt: dispatched, then marked uncertain, as after a lost backend response.
func uncertainHost(t *testing.T) (string, int64) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-tui-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx := context.Background()
	database := filepath.Join(dir, "state.sqlite")
	if err = os.WriteFile(database, nil, 0600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(database)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := st.Send(ctx, "work", "send-1", "Inspect the build")
	if err != nil {
		t.Fatal(err)
	}
	if err = st.BeginDispatch(ctx, receipt.AttemptID, "fixture-ref"); err != nil {
		t.Fatal(err)
	}
	if err = st.MarkUncertain(ctx, receipt.AttemptID, "fixture-ref"); err != nil {
		t.Fatal(err)
	}
	if err = st.Close(); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	t.Cleanup(func() { h.Close(); <-done })
	return filepath.Join(dir, "host.sock"), receipt.AttemptID
}

func hostAttempts(t *testing.T, socket string) []store.Attempt {
	t.Helper()
	got, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || got.Snapshot == nil {
		t.Fatalf("snapshot: %+v %v", got, err)
	}
	return got.Snapshot.Attempts
}

func TestApprovedContinuationRequiresExplicitControl(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	socket, id := uncertainHost(t)
	m := model{socket: socket, outbox: filepath.Join(t.TempDir(), "outbox"), space: "work", width: 80, height: 24, surface: "Tasks", input: newComposer(), replyTarget: threadReplyTarget(),
		attempts: []store.Attempt{{ID: id, MessageID: 1, State: "uncertain"}}}

	// No key by itself continues: not Enter on an empty composer, not the former Ctrl+E or Ctrl+G bindings, not y.
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, ctrlKey('e'), ctrlKey('g'), runeKey('y')} {
		next, _ := m.Update(key)
		if got := next.(model); got.pending != nil || got.busy {
			t.Fatalf("%s started %+v", key.String(), got.pending)
		}
	}

	m.input.SetValue("")
	m = typeText(t, m, "/attempt-continue "+strconv.FormatInt(id, 10))
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd == nil || m.pending == nil || m.pending.Command != "continue-attempt" || m.pending.AttemptID != id {
		t.Fatalf("the submitted command did not request continuation: %+v notice=%q", m.pending, m.notice)
	}
	if m.input.Value() != "" || m.surface != "Thread" {
		t.Fatalf("a submitted composer command should clear the composer and show Thread: draft=%q surface=%s", m.input.Value(), m.surface)
	}
	next, _ = m.Update(cmd())
	m = next.(model)
	if m.pending != nil || m.notice != "" {
		t.Fatalf("host did not acknowledge the continuation: pending=%+v notice=%q", m.pending, m.notice)
	}
	var parent, child *store.Attempt
	attempts := hostAttempts(t, socket)
	for i := range attempts {
		switch {
		case attempts[i].ID == id:
			parent = &attempts[i]
		case attempts[i].ParentAttemptID == id:
			child = &attempts[i]
		}
	}
	if parent == nil || parent.State != "uncertain" || child == nil || child.State != "pending" || len(attempts) != 2 {
		t.Fatalf("host did not record exactly one continuation of the still-uncertain attempt: %+v", attempts)
	}
}
