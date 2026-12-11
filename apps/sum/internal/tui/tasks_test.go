package tui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func TestAttachCommandPinsVerifiedSocketAndClearsInheritedHCScope(t *testing.T) {
	t.Setenv("HC_SOCKET", "/tmp/inherited.sock")
	t.Setenv("HC_SESSION", "inherited-session")
	t.Setenv("HC_TERMINAL_ID", "inherited-terminal")
	t.Setenv("HC_TERMINAL_SOCKET", "/tmp/inherited-terminal.sock")
	t.Setenv("HC_SCOPE", "inherited-scope")
	cmd := attachCommand("t3", "/tmp/verified.sock")
	if cmd == nil {
		t.Fatal("verified attach did not build a command")
	}
	if len(cmd.Args) != 4 || cmd.Args[1] != "attach" || cmd.Args[2] != "--" || cmd.Args[3] != "t3" {
		t.Fatalf("attach argv: %+v", cmd.Args)
	}
	env := map[string]string{}
	for _, item := range cmd.Env {
		key, value, _ := strings.Cut(item, "=")
		env[key] = value
	}
	if env["HC_SOCKET"] != "/tmp/verified.sock" {
		t.Fatalf("attach env HC_SOCKET: %+v", env)
	}
	for _, key := range []string{"HC_SESSION", "HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SCOPE"} {
		if _, ok := env[key]; ok {
			t.Fatalf("attach inherited %s: %+v", key, env)
		}
	}
}

func TestAttachCommandRefusesMissingEmptyAndRelativeSockets(t *testing.T) {
	for _, socket := range []string{"", "relative.sock", "tmp/verified.sock"} {
		if cmd := attachCommand("t3", socket); cmd != nil {
			t.Fatalf("socket %q built attach argv %+v", socket, cmd.Args)
		}
	}
	if cmd := attachCommand("t3", "/tmp/verified.sock"); cmd == nil {
		t.Fatal("absolute verified socket did not build an attach command")
	}
}

func TestAttachResponseWithoutVerifiedSocketSpawnsNoProcess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		socket string
	}{
		{name: "missing"},
		{name: "empty", socket: ""},
		{name: "relative", socket: "relative.sock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := model{}
			next, cmd := m.Update(response{command: "attach-worker", value: protocol.Response{Attach: "t3", AttachSocket: tc.socket}})
			if cmd != nil {
				t.Fatalf("attach response socket %q spawned a process command", tc.socket)
			}
			updated := next.(model)
			if !strings.Contains(updated.notice, "verified absolute HC socket") {
				t.Fatalf("attach refusal notice %q", updated.notice)
			}
		})
	}
}

func TestApprovedWorkerCommandsOutlastStartup(t *testing.T) {
	if requestTimeout("send-worker") <= 5*time.Second || requestTimeout("launch-worker") <= 5*time.Second {
		t.Fatal("worker commands still use the short request timeout")
	}
}

func TestApprovedTaskCommandsKeepSurroundingSpaceOutOfThePayload(t *testing.T) {
	add, ok := taskRequest("work", " /task-add Ship the board on-request ", "id")
	if !ok || add.Text != "Ship the board" || add.Policy != "on-request" {
		t.Fatalf("add: %+v %v", add, ok)
	}
	send, ok := taskRequest("work", " /task-send 4  hello ", "id")
	if !ok || send.Text != "hello" || send.TaskID != 4 {
		t.Fatalf("send: %+v %v", send, ok)
	}
}

func TestApprovedThreadCommandsShowTheBoardAndRefuseAttachWithoutAWriter(t *testing.T) {
	if attachCommand("", "") != nil {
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
	m2, _ = m.Update(attached)
	m = m2.(model)
	input.SetValue("/task-inspect " + strconv.FormatInt(m.task.ID, 10))
	m.input = input
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	inspected := cmd().(response)
	m2, _ = m.Update(inspected)
	m = m2.(model)
	view = m.View().Content
	if !strings.Contains(view, "Task") || !strings.Contains(view, "backlog") {
		t.Fatalf("inspect without a writer: %s", view)
	}
	input.SetValue("/task-launch")
	m.input = input
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(model)
	if cmd != nil || !strings.Contains(m.notice, "Usage:") {
		t.Fatalf("malformed task command was sent: %v %s", cmd, m.notice)
	}
	req, ok := taskRequest("work", "/task-launch 3 pin grok no_parent /work -- grok brief", "id")
	if !ok || req.Command != "launch-worker" || len(req.Argv) != 2 || req.Cwd != "/work" {
		t.Fatalf("launch command: %+v %v", req, ok)
	}
	req, ok = taskRequest("work", "/task-launch 3 pin grok no_parent \"/work tree\" -- grok brief", "id")
	if !ok || req.Cwd != "/work tree" {
		t.Fatalf("quoted launch: %+v %v", req, ok)
	}
	req, ok = taskRequest("work", "/task-admit 4 reserve /checkout", "id")
	if !ok || req.Command != "admit-worker" || req.Cwd != "/checkout" || req.Coordination != "" {
		t.Fatalf("admit without namespace: %+v %v", req, ok)
	}
	req, ok = taskRequest("work", "/task-select 4 worker /checkout /policy", "id")
	if !ok || req.Command != "select-worker" || req.Cwd != "/checkout" || req.PolicyPath != "/policy" || req.Coordination != "" {
		t.Fatalf("select without options: %+v %v", req, ok)
	}
	req, ok = taskRequest("work", "/task-select 4 worker /checkout /policy /coordination preference use-before-reset", "id")
	if !ok || req.Command != "select-worker" || req.Preference != "use-before-reset" || req.Pin != "" || req.Cwd != "/checkout" || req.Checkout != "" {
		t.Fatalf("select command: %+v %v", req, ok)
	}
	req, ok = taskRequest("work", "/task-select 4 worker \"/work tree\" /policy remainder \"/quota file.json\" project sum", "id")
	if !ok || req.Cwd != "/work tree" || len(req.Remainder) != 1 || req.Remainder[0] != "/quota file.json" || req.Repo != "sum" {
		t.Fatalf("quoted select command: %+v %v", req, ok)
	}
}

func TestInspectShowsSelectionReason(t *testing.T) {
	m := model{width: 80, height: 24, space: "work", task: &store.WorkTask{ID: 4, Lifecycle: "active", Activity: "idle", Group: "queued", Selection: &store.Selection{Text: "pin grok-4-7-high-worker; preference balance-included-capacity; excluded codex-astra-62-med-fast", ReservationState: "uncertain", Coordination: "/coordination"}}}
	view := m.View().Content
	if !strings.Contains(view, "pin grok-4-7-high-worker") || !strings.Contains(view, "excluded codex-astra-62-med-fast") || !strings.Contains(view, "uncertain") {
		t.Fatalf("inspect view: %s", view)
	}
}
