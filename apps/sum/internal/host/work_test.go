package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type scriptedLauncher struct {
	t        *testing.T
	dir      string
	args     []string
	listOK   bool
	found    []store.ListedTerminal
	status   string
	known    bool
	finished bool
}

func (s *scriptedLauncher) Launch(ctx context.Context, args []string) (store.LaunchRecord, error) {
	s.args = append([]string(nil), args...)
	reader, err := store.Open(filepath.Join(s.dir, "state.sqlite"))
	if err != nil {
		s.t.Fatal(err)
	}
	defer reader.Close()
	task, err := reader.InspectTask(ctx, "work", 1, 1)
	if err != nil {
		s.t.Fatal(err)
	}
	if len(task.Intents) != 1 || task.Intents[0].State != "dispatching" {
		s.t.Fatalf("HC was called before the intent commit: %+v", task.Intents)
	}
	return store.LaunchRecord{Kind: "started", Address: "t7", Host: "local"}, nil
}
func (s *scriptedLauncher) List(context.Context, string) (bool, []store.ListedTerminal, error) {
	return s.listOK, s.found, nil
}
func (s *scriptedLauncher) Get(context.Context, string) (bool, string, bool, error) {
	return s.known, s.status, s.finished, nil
}
func (s *scriptedLauncher) Send(context.Context, string, string) error { return nil }
func (s *scriptedLauncher) Read(context.Context, string) (string, error) {
	return "worker screen", nil
}
func (s *scriptedLauncher) Interrupt(context.Context, string) (bool, error) { return true, nil }

func TestApprovedHostLaunchKeepsOneWriterAcrossRestart(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-work-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	scripted := &scriptedLauncher{t: t, dir: dir, listOK: true}
	h.SetLauncher(scripted)
	h.SetClock(func() time.Time { return time.UnixMilli(1_700_000_000_000) })
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	conn, err := net.Dial("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	call := func(req protocol.Request) protocol.Response {
		t.Helper()
		if err := json.NewEncoder(conn).Encode(req); err != nil {
			t.Fatal(err)
		}
		var out protocol.Response
		if err := json.NewDecoder(conn).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Native worker", Policy: "on-request"})
	if created.Error != "" || created.Task == nil || created.Task.Group != "backlog" {
		t.Fatalf("create: %+v", created)
	}
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID})
	if started.Error != "" || started.Task.Lifecycle != "active" || started.Task.Group != "queued" {
		t.Fatalf("start: %+v", started)
	}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "codex-astra-62-med-fast", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if launched.Error != "" || launched.Task.Writer == nil || launched.Task.Writer.Address != "t7" {
		t.Fatalf("launch: %+v", launched)
	}
	joined := strings.Join(scripted.args, " ")
	if !strings.Contains(joined, "--no-daemon") || !strings.Contains(joined, "--no-parent") {
		t.Fatalf("argv: %s", joined)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	<-done
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.SetLauncher(scripted)
	go reopened.Serve()
	conn, err = net.Dial("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	inspected := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: created.Task.ID})
	if inspected.Error != "" || inspected.Task.Writer == nil || inspected.Task.Writer.Address != "t7" || !inspected.Task.Writer.Claimed {
		t.Fatalf("restart: %+v", inspected)
	}
	duplicate := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "codex-astra-62-med-fast", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if duplicate.Error == "" {
		t.Fatal("restart launched a second writer")
	}
	scripted.found = []store.ListedTerminal{{Address: "t7", Name: inspected.Task.Intents[0].Name, Live: true}}
	reconciled := call(protocol.Request{Version: protocol.Version, Command: "reconcile-worker", Space: "work", TaskID: created.Task.ID})
	if reconciled.Error != "" || reconciled.Task.Writer.Address != "t7" {
		t.Fatalf("reconcile: %+v", reconciled)
	}
	if reconciled.Task.Writer == nil || !reconciled.Task.Writer.Claimed {
		t.Fatal("reconcile released the only writer")
	}
	reopened.Close()
}

type errorLauncher struct{ err error }

func (e errorLauncher) Launch(context.Context, []string) (store.LaunchRecord, error) {
	return store.LaunchRecord{}, e.err
}
func (errorLauncher) List(context.Context, string) (bool, []store.ListedTerminal, error) {
	return false, nil, nil
}
func (errorLauncher) Get(context.Context, string) (bool, string, bool, error) {
	return false, "", false, nil
}
func (errorLauncher) Send(context.Context, string, string) error      { return nil }
func (errorLauncher) Read(context.Context, string) (string, error)    { return "", nil }
func (errorLauncher) Interrupt(context.Context, string) (bool, error) { return false, nil }

func TestApprovedLostLaunchStaysUnresolvedUntilTheBinaryIsMissing(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-lost-launch-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetLauncher(errorLauncher{err: errors.New("connection reset")})
	h.SetClock(func() time.Time { return time.UnixMilli(1_700_000_000_000) })
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { h.Close(); <-done }()
	conn, err := net.Dial("unix", filepath.Join(dir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	call := func(req protocol.Request) protocol.Response {
		t.Helper()
		if err := json.NewEncoder(conn).Encode(req); err != nil {
			t.Fatal(err)
		}
		var out protocol.Response
		if err := json.NewDecoder(conn).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Lost launch", Policy: "on-request"})
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID})
	if started.Error != "" {
		t.Fatal(started.Error)
	}
	lost := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: t.TempDir()})
	seen := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: created.Task.ID})
	if lost.Error == "" || seen.Task == nil || len(seen.Task.Intents) == 0 || seen.Task.Intents[0].State != "ambiguous" {
		t.Fatalf("lost launch: %+v inspect %+v", lost, seen)
	}
	duplicate := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if duplicate.Error == "" {
		t.Fatal("ambiguous launch allowed a second writer")
	}
	other := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "other", Text: "Missing binary", Policy: "on-request"})
	started = call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: other.Task.ID})
	if started.Error != "" {
		t.Fatal(started.Error)
	}
	h.SetLauncher(errorLauncher{err: exec.ErrNotFound})
	missing := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: other.Task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: t.TempDir()})
	missingSeen := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: other.Task.ID})
	if missing.Error == "" || missingSeen.Task == nil || len(missingSeen.Task.Intents) == 0 || missingSeen.Task.Intents[0].State != "nonstart" {
		t.Fatalf("missing binary: %+v inspect %+v", missing, missingSeen)
	}
	bin := filepath.Join(t.TempDir(), "hc")
	if err = os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, _, getErr := realLauncher{bin: bin}.Get(context.Background(), "t1")
	if getErr == nil || getErr.Error() == "" {
		t.Fatalf("empty get failure: %v", getErr)
	}
}
