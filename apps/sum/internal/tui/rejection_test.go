package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestApprovedHostRejectionClearsPendingButTransportDoesNot(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-rejection-")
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
	req := protocol.Request{Command: "send", Space: "work", RequestID: "0123456789abcdef0123456789abcdef"}
	m := model{socket: filepath.Join(dir, "host.sock"), outbox: filepath.Join(dir, "outbox"), space: "work", pending: &req}
	if err = savePending(m.outbox, req); err != nil {
		t.Fatal(err)
	}
	next, _ := m.Update(m.request(req, true)())
	m = next.(model)
	if m.pending != nil {
		t.Fatal("host rejection left the request pending")
	}
	if _, err = os.Stat(filepath.Join(m.outbox, req.RequestID+".json")); !os.IsNotExist(err) {
		t.Fatalf("rejected outbox entry remains: %v", err)
	}
	if err = savePending(m.outbox, req); err != nil {
		t.Fatal(err)
	}
	m.pending = &req
	m.socket = filepath.Join(dir, "missing.sock")
	next, _ = m.Update(m.request(req, true)())
	m = next.(model)
	if m.pending == nil {
		t.Fatal("transport failure lost pending request")
	}
	if _, err = os.Stat(filepath.Join(m.outbox, req.RequestID+".json")); err != nil {
		t.Fatalf("transport failure lost outbox entry: %v", err)
	}
}
func TestApprovedOutboxAcceptsDomainMutationCommands(t *testing.T) {
	for _, command := range []string{"edit-memory", "edit-skill", "save-custom-view", "invoke-view-action"} {
		t.Run(command, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "outbox")
			req := protocol.Request{Command: command, Space: "work", RequestID: "0123456789abcdef0123456789abcdef"}
			if err := savePending(dir, req); err != nil {
				t.Fatal(err)
			}
			loaded, err := loadPending(dir, "work")
			if err != nil || loaded == nil || loaded.Command != command {
				t.Fatalf("pending domain mutation was not recovered: %+v %v", loaded, err)
			}
		})
	}
}

func TestApprovedOutboxRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	link := filepath.Join(root, "outbox")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	req := protocol.Request{Command: "send", Space: "work", RequestID: "0123456789abcdef0123456789abcdef", Text: "Inspect the build"}
	if err := savePending(link, req); err == nil {
		t.Fatal("followed outbox directory symlink")
	}
	dir := filepath.Join(root, "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "note"), filepath.Join(dir, req.RequestID+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPending(dir, "work"); err == nil {
		t.Fatal("followed pending entry symlink")
	}
}
func TestApprovedUncertainThreadKeepsPartialHistory(t *testing.T) {
	m := model{space: "work", width: 80, height: 30, messages: []store.Message{{ID: 3, Text: "Inspect the build"}}, attempts: []store.Attempt{{ID: 4, MessageID: 3, State: "uncertain", Text: "Checking the logs"}}}
	text := m.View().Content
	for _, want := range []string{"unknown outcome", "Inspect the build", "Checking the logs"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}
	m.width = 60
	text = m.View().Content
	if !strings.Contains(text, "Resize the terminal") {
		t.Fatal("missing narrow-terminal guidance")
	}
}
