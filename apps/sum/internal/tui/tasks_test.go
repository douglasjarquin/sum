package tui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
)

func TestApprovedThreadCommandsShowTheBoardAndRefuseAttachWithoutAWriter(t *testing.T) {
	if attachCommand("") != nil {
		t.Fatal("an empty address built an attach command")
	}
	dir, err := os.MkdirTemp("/tmp", "sum-tui-board-")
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
	input.SetValue("/task-add Ship the board on-request")
	m := model{socket: filepath.Join(dir, "host.sock"), outbox: filepath.Join(dir, "outbox"), space: "work", input: input, width: 80, height: 24}
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("task command did not call the host")
	}
	m = next.(model)
	created := cmd().(response)
	m2, _ := m.Update(created)
	m = m2.(model)
	if m.task == nil || m.task.Group != "backlog" {
		t.Fatalf("thread create: %+v %s", m.task, created.err)
	}
	input.SetValue("/board")
	m.input = input
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	boarded := cmd().(response)
	m2, _ = m.Update(boarded)
	m = m2.(model)
	view := m.View().Content
	if !strings.Contains(view, "Backlog") || !strings.Contains(view, "Ship the board") {
		t.Fatalf("board view: %s", view)
	}
	input.SetValue("/task-attach " + strconv.FormatInt(m.task.ID, 10))
	m.input = input
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	attached := cmd().(response)
	if attached.err == nil || attached.value.Attach != "" {
		t.Fatalf("attach without a writer: %+v", attached)
	}
}
