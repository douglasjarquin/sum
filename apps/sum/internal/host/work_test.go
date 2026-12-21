package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/hcclient"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type scriptedLauncher struct {
	t                *testing.T
	dir              string
	args             []string
	guards           []string
	keys             []string
	screen           string
	screens          []string
	listOK           bool
	found            []store.ListedTerminal
	status           string
	known            bool
	finished         bool
	sendFails        int
	statusAfterFails string
	gets             int
	idleAfterGets    int
	idleAfterKeys    bool
	template         string
	readback         []string
	terminal         *terminalReadback
	readbackCalls    []string
	blockReadback    bool
	readbackDeadline time.Time
	listDeadline     time.Time
}

func TestNamedCommandIdentity(t *testing.T) {
	t.Parallel()
	if !namedCommandAgrees("grok", "grok", "/home/u/.grok/downloads/grok-macos-aarch64", false) {
		t.Fatal("a canonical-only alias was refused")
	}
	if namedCommandAgrees("grok", "devin", "/opt/devin", false) || namedCommandAgrees("codex", "codex", "/opt/codex", false) {
		t.Fatal("a true mismatch was accepted")
	}
}

func TestMissingAddressStaysUncertain(t *testing.T) {
	t.Parallel()
	if admissionOutcome("reconciled_lost", "lost") != "ambiguous" {
		t.Fatal("a missing known address was treated as finished")
	}
	if admissionOutcome("reconciled_lost", "finished") != "finished" || admissionOutcome("reconciled_nonstart", "nonstart") != "nonstart" {
		t.Fatal("a matched HC outcome was not kept")
	}
}

func cwdFromArgs(args []string) string {
	for i, arg := range args {
		if arg == "--cwd" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func (s *scriptedLauncher) launchBinding(context.Context) (launchAuthority, error) {
	return launchAuthority{Core: hcclient.CoreIdentity{ID: "scripted-core", Generation: 1}, Host: "local", Account: "scripted-account"}, nil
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
	return store.LaunchRecord{Kind: "started", Address: "t7", Host: "local", Workspace: cwdFromArgs(args)}, nil
}
func (s *scriptedLauncher) List(ctx context.Context, _ string) (bool, []store.ListedTerminal, error) {
	s.listDeadline, _ = ctx.Deadline()
	return s.listOK, s.found, nil
}
func (s *scriptedLauncher) ObservedSession(context.Context, string) (string, string, string, error) {
	return cwdFromArgs(lastLaunchArgs(s.args)), "local", "", nil
}
func (s *scriptedLauncher) ObservedArgv(context.Context, string) ([]string, error) {
	args := lastLaunchArgs(s.args)
	for i, arg := range args {
		if arg == "--" && i+1 < len(args) {
			return append([]string(nil), args[i+1:]...), nil
		}
	}
	return nil, nil
}
func lastLaunchArgs(args []string) []string {
	start := 0
	for i, arg := range args {
		if arg == "run" {
			start = i
		}
	}
	return args[start:]
}
func (s *scriptedLauncher) Readback(ctx context.Context, address string) (terminalReadback, error) {
	s.readbackCalls = append(s.readbackCalls, address)
	s.readbackDeadline, _ = ctx.Deadline()
	if s.blockReadback {
		<-ctx.Done()
		return terminalReadback{}, ctx.Err()
	}
	if s.terminal != nil {
		return *s.terminal, nil
	}
	argv, err := s.ObservedArgv(ctx, address)
	if err != nil {
		return terminalReadback{}, err
	}
	if len(s.readback) > 0 {
		argv = append([]string(nil), s.readback...)
	} else if len(argv) > 0 && argv[0] == s.template {
		if command, ok := store.TemplateCommand(s.template); ok {
			if fields, fieldsErr := store.CommandFields(command); fieldsErr == nil {
				argv = fields
			}
		}
	}
	workspace, host, account, err := s.ObservedSession(ctx, address)
	if err != nil {
		return terminalReadback{}, err
	}
	name, taskID, attempt := launchTestIdentity(s.args)
	return terminalReadback{Live: !s.finished, Finished: s.finished, Workspace: workspace, Host: host, Account: account, Model: s.template, Template: s.template, Address: address, Name: name, TaskID: taskID, Attempt: attempt, CoreID: "scripted-core", CoreGeneration: 1, Argv: argv}, nil
}
func launchTestIdentity(args []string) (string, int64, int64) {
	var name string
	var taskID, attempt int64
	for i, arg := range args {
		if i+1 >= len(args) {
			continue
		}
		switch arg {
		case "--name":
			name = args[i+1]
		case "--label":
			key, value, _ := strings.Cut(args[i+1], "=")
			if key == "sum_task" {
				taskID, _ = strconv.ParseInt(value, 10, 64)
			}
			if key == "sum_attempt" {
				attempt, _ = strconv.ParseInt(value, 10, 64)
			}
		}
	}
	return name, taskID, attempt
}

func (s *scriptedLauncher) Get(context.Context, string) (bool, string, bool, error) {
	s.gets++
	status := s.status
	if s.idleAfterGets > 0 && s.gets >= s.idleAfterGets {
		status = "idle"
	}
	return s.known, status, s.finished, nil
}
func (s *scriptedLauncher) Send(_ context.Context, _, _, guard string) error {
	s.guards = append(s.guards, guard)
	if s.sendFails > 0 {
		s.sendFails--
		if s.statusAfterFails != "" {
			s.status = s.statusAfterFails
		}
		return errors.New("t1 is still starting: its output has not settled")
	}
	return nil
}
func (s *scriptedLauncher) Read(context.Context, string) (string, error) {
	if len(s.screens) > 0 {
		screen := s.screens[0]
		s.screens = s.screens[1:]
		return screen, nil
	}
	if s.screen != "" {
		return s.screen, nil
	}
	return "worker screen", nil
}
func (s *scriptedLauncher) Keys(_ context.Context, _ string, keys []string) error {
	s.keys = append(s.keys, keys...)
	if s.idleAfterKeys {
		s.status = "idle"
	}
	return nil
}
func (s *scriptedLauncher) Interrupt(context.Context, string) (bool, error) {
	return true, nil
}

func TestApprovedHostLaunchKeepsOneWriterAcrossRestart(t *testing.T) {
	t.Parallel()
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
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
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
func (errorLauncher) ObservedArgv(context.Context, string) ([]string, error) { return nil, nil }
func (errorLauncher) ObservedSession(context.Context, string) (string, string, string, error) {
	return "", "", "", errors.New("hc readback does not match the verified launch")
}
func (errorLauncher) Readback(context.Context, string) (terminalReadback, error) {
	return terminalReadback{}, errors.New("hc readback does not match the verified launch")
}
func (errorLauncher) Send(context.Context, string, string, string) error { return nil }
func (errorLauncher) Read(context.Context, string) (string, error)       { return "", nil }
func (errorLauncher) Keys(context.Context, string, []string) error       { return nil }
func (errorLauncher) Interrupt(context.Context, string) (bool, error)    { return false, nil }

func TestApprovedLostLaunchStaysUnresolvedUntilTheBinaryIsMissing(t *testing.T) {
	t.Parallel()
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
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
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
	started = call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: other.Task.ID, RequestID: "test-start-other-task", ExpectedRevision: other.Task.Revision})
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

// docs/decisions/hc-runtime.md and skills/sum-work: send follows idle or done, refuses other statuses, and confirms only a directory-trust prompt for the launch directory.
func TestApprovedSendFollowsStatusAndConfirmsOnlyDirectoryTrust(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-send-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	scripted := &scriptedLauncher{t: t, dir: dir, known: true, status: "idle"}
	h.SetLauncher(scripted)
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
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Send", Policy: "on-request"})
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
	if started.Error != "" {
		t.Fatal(started.Error)
	}
	cwd := t.TempDir()
	canonical, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	scripted.screens = []string{
		"Do you trust the authors of this directory?\n" + canonical + "\n1 Yes, trust\n2 No, exit",
		"ready",
	}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "devin", Argv: []string{"devin"}, Parentage: "no_parent", Cwd: cwd})
	if launched.Error != "" {
		t.Fatal(launched.Error)
	}
	sent := call(protocol.Request{Version: protocol.Version, Command: "send-worker", Space: "work", TaskID: created.Task.ID, Text: "Reply with the single word ready."})
	if sent.Error != "" || sent.Task == nil || len(sent.Task.Intents) == 0 || !sent.Task.Intents[0].FirstSent {
		t.Fatalf("trust send: %+v", sent)
	}
	if strings.Join(scripted.keys, " ") != "enter" || len(scripted.guards) != 1 || scripted.guards[0] != "idle" {
		t.Fatalf("keys %v guards %v", scripted.keys, scripted.guards)
	}
	before := len(scripted.guards)
	for _, status := range []string{"working", "blocked", "error", ""} {
		scripted.status = status
		refused := call(protocol.Request{Version: protocol.Version, Command: "send-worker", Space: "work", TaskID: created.Task.ID, Text: "again"})
		want := status
		if want == "" {
			want = "unknown"
		}
		if refused.Error != "send refused: status "+want || len(scripted.guards) != before {
			t.Fatalf("status %q: %+v guards %v", status, refused, scripted.guards)
		}
	}
	scripted.status = "done"
	follow := call(protocol.Request{Version: protocol.Version, Command: "send-worker", Space: "work", TaskID: created.Task.ID, Text: "follow up"})
	if follow.Error != "" || len(scripted.guards) != before+1 || scripted.guards[before] != "" {
		t.Fatalf("done send: %+v guards %v", follow, scripted.guards)
	}
	auth := &scriptedLauncher{screen: "Sign in to continue\npassword", known: true, status: "idle"}
	if _, err = h.confirmDirectoryTrust(context.Background(), auth, "t7", cwd, "", false, nil); err == nil || len(auth.keys) != 0 {
		t.Fatalf("auth dialog was confirmed: %v keys %v", err, auth.keys)
	}
	bin := filepath.Join(t.TempDir(), "hc")
	log := filepath.Join(t.TempDir(), "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + log + "\nprintf '%s\\n' '{\"error\":{\"kind\":\"status_mismatch\",\"message\":\"not idle\"}}'\nexit 10\n"
	if err = os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sendErr := realLauncher{bin: bin}.Send(context.Background(), "t3", "two words", "idle")
	if sendErr == nil || sendErr.Error() != "not idle" {
		t.Fatalf("send error: %v", sendErr)
	}
	recorded, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(recorded), "send --json --if idle -- t3 two words") || strings.Contains(string(recorded), "--force") {
		t.Fatalf("send argv: %s", recorded)
	}
}

func TestApprovedUnreportedLiveStatusWaitsBeforeSend(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-unreported-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	scripted := &scriptedLauncher{t: t, dir: dir, known: true, status: "", idleAfterGets: 2}
	h.SetLauncher(scripted)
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
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Wait", Policy: "on-request"})
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
	if started.Error != "" {
		t.Fatal(started.Error)
	}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if launched.Error != "" {
		t.Fatal(launched.Error)
	}
	sent := call(protocol.Request{Version: protocol.Version, Command: "send-worker", Space: "work", TaskID: created.Task.ID, Text: "Reply with the single word ready."})
	if sent.Error != "" || len(scripted.guards) != 1 || scripted.guards[0] != "idle" {
		t.Fatalf("unreported send: %+v guards %v", sent.Error, scripted.guards)
	}
}

func TestApprovedTrustPromptKeysAndSettlingSend(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-trust-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetScreenTiming(time.Millisecond, time.Second)
	spaced := filepath.Join(t.TempDir(), "my work")
	if err = os.Mkdir(spaced, 0o755); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(spaced)
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(canonical)
	grok := &scriptedLauncher{known: true, status: "idle", screens: []string{
		"Do you trust the contents of this directory?\n/p/tmp/header\n" + canonical + "\nYes, proceed y\nNo, quit n",
		"Do you trust the contents of this directory?\n/p/tmp/header\n" + canonical + "\nYes, proceed y\nNo, quit n",
		"ready",
	}}
	confirmed, err := h.confirmDirectoryTrust(context.Background(), grok, "t3", spaced, "", false, nil)
	if err != nil || !confirmed || strings.Join(grok.keys, " ") != "y" {
		t.Fatalf("grok trust: %v confirmed %v keys %v", err, confirmed, grok.keys)
	}
	broader := &scriptedLauncher{known: true, screen: "Do you trust this directory?\n" + parent + "\nYes, proceed y"}
	if _, err = h.confirmDirectoryTrust(context.Background(), broader, "t3", spaced, "", false, nil); err == nil {
		t.Fatal("parent directory was trusted")
	}
	elevated := &scriptedLauncher{known: true, screen: "Do you trust this directory?\n" + canonical + "\nYes, proceed y\nbypass permissions"}
	if _, err = h.confirmDirectoryTrust(context.Background(), elevated, "t3", spaced, "", false, nil); err == nil {
		t.Fatal("permission elevation was trusted")
	}
	scripted := &scriptedLauncher{t: t, dir: dir, known: true, status: "idle", sendFails: 1}
	h.SetLauncher(scripted)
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
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Settle", Policy: "on-request"})
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
	if started.Error != "" {
		t.Fatal(started.Error)
	}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if launched.Error != "" {
		t.Fatal(launched.Error)
	}
	sent := call(protocol.Request{Version: protocol.Version, Command: "send-worker", Space: "work", TaskID: created.Task.ID, Text: "Reply with the single word ready."})
	if sent.Error != "" || len(scripted.guards) != 2 || scripted.guards[0] != "idle" || scripted.guards[1] != "idle" {
		t.Fatalf("settling send: %+v guards %v", sent.Error, scripted.guards)
	}
	footer := &scriptedLauncher{known: true, status: "idle", screen: "Grok\n--permission-mode bypassPermissions\n12% tokens"}
	confirmed, err = h.confirmDirectoryTrust(context.Background(), footer, "t3", spaced, "", false, nil)
	if err != nil || confirmed || len(footer.keys) != 0 {
		t.Fatalf("footer was treated as a dialog: %v confirmed %v keys %v", err, confirmed, footer.keys)
	}
}

func TestApprovedPreStatusTrustDialogIsReadWithoutAStatusWait(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-trust-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	canonical, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	prompt := "Do you trust this directory?\n" + canonical + "\nYes, trust"
	scripted := &scriptedLauncher{t: t, dir: dir, known: true, status: "blocked", idleAfterKeys: true, screens: []string{"splash", prompt, "ready"}}
	h.SetScreenTiming(time.Millisecond, time.Second)
	h.SetLauncher(scripted)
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
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Trust", Policy: "on-request"})
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
	if started.Error != "" {
		t.Fatal(started.Error)
	}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "devin", Argv: []string{"devin"}, Parentage: "no_parent", Cwd: canonical})
	if launched.Error != "" {
		t.Fatal(launched.Error)
	}
	sent := call(protocol.Request{Version: protocol.Version, Command: "send-worker", Space: "work", TaskID: created.Task.ID, Text: "Reply with the single word ready."})
	if sent.Error != "" || strings.Join(scripted.keys, " ") != "enter" || len(scripted.guards) != 1 {
		t.Fatalf("blocked trust: %+v keys %v guards %v", sent.Error, scripted.keys, scripted.guards)
	}
}

func TestApprovedScreenBudgetCoversHarnessStartup(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-budget-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	pause, budget := h.screenTiming()
	if budget < 5*time.Second || pause < 100*time.Millisecond {
		t.Fatalf("screen timing %s / %s is too short for a harness", pause, budget)
	}
}

func TestApprovedUndeliveredSendStaysUnsent(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-settle-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetScreenTiming(time.Millisecond, time.Second)
	scripted := &scriptedLauncher{t: t, dir: dir, known: true, status: "idle", sendFails: 1, statusAfterFails: "working"}
	h.SetLauncher(scripted)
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
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Settle", Policy: "on-request"})
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
	if started.Error != "" {
		t.Fatal(started.Error)
	}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if launched.Error != "" {
		t.Fatal(launched.Error)
	}
	sent := call(protocol.Request{Version: protocol.Version, Command: "send-worker", Space: "work", TaskID: created.Task.ID, Text: "Reply with the single word ready."})
	if sent.Error == "" || strings.Contains(sent.Error, "output has not settled") {
		t.Fatalf("undelivered send looked successful: %+v", sent.Error)
	}
	inspected := call(protocol.Request{Version: protocol.Version, Command: "inspect-task", Space: "work", TaskID: created.Task.ID})
	if inspected.Task == nil || len(inspected.Task.Intents) == 0 || inspected.Task.Intents[0].FirstSent {
		t.Fatalf("undelivered brief was marked sent: %+v", inspected.Task)
	}
}

func TestApprovedDoneDuringSettleStillSends(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-done-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetScreenTiming(time.Millisecond, time.Second)
	scripted := &scriptedLauncher{t: t, dir: dir, known: true, status: "idle", sendFails: 1, statusAfterFails: "done"}
	h.SetLauncher(scripted)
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
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Done", Policy: "on-request"})
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
	if started.Error != "" {
		t.Fatal(started.Error)
	}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "codex", Argv: []string{"codex", "--no-daemon"}, Parentage: "no_parent", Cwd: t.TempDir()})
	if launched.Error != "" {
		t.Fatal(launched.Error)
	}
	sent := call(protocol.Request{Version: protocol.Version, Command: "send-worker", Space: "work", TaskID: created.Task.ID, Text: "Reply with the single word ready."})
	if sent.Error != "" || len(scripted.guards) != 2 || scripted.guards[1] != "" {
		t.Fatalf("done settle: %+v guards %v", sent.Error, scripted.guards)
	}
}

func TestApprovedLoginAfterTrustIsNotARemainingPrompt(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/tmp", "sum-login-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.SetScreenTiming(time.Millisecond, time.Second)
	cwd := t.TempDir()
	canonical, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	prompt := "Do you trust this directory?\n" + canonical + "\nYes, trust"
	scripted := &scriptedLauncher{known: true, status: "idle", screens: []string{prompt, "How would you like to log in?"}}
	confirmed, err := h.confirmDirectoryTrust(context.Background(), scripted, "t3", cwd, "", false, nil)
	if confirmed || err == nil || err.Error() != "send refused: unrecognized dialog" {
		t.Fatalf("login after trust: %v confirmed %v", err, confirmed)
	}
}

func TestFinishedRejectionDoesNotReplaceTheCurrentAttempt(t *testing.T) {
	t.Parallel()
	task := store.WorkTask{Intents: []store.WorkIntent{
		{ID: 1, State: "rejected", Outcome: "rejected"},
		{ID: 2, State: "started", Outcome: "started"},
	}}
	if got := launchingIntentID(task); got != 2 {
		t.Fatalf("finished rejection replaced the current attempt: %d", got)
	}
	unfinished := store.WorkTask{Intents: []store.WorkIntent{
		{ID: 3, State: "ambiguous", Outcome: "rejected"},
		{ID: 4, State: "started", Outcome: "started"},
	}}
	if got := launchingIntentID(unfinished); got != 3 {
		t.Fatalf("unfinished rejection was skipped: %d", got)
	}
	if claimOwned(admission.Receipt{}, 3) {
		t.Fatal("empty shared claim owned a concrete attempt")
	}
	if !claimOwned(admission.Receipt{DispatchClaim: "3"}, 3) {
		t.Fatal("owning claim was refused")
	}
}

func TestNamedReadbackAcceptsTheDocumentedShellForm(t *testing.T) {
	t.Parallel()
	expected := []string{"/bin/grok", "--model", "grok-4"}
	scalar := "/bin/grok --model grok-4"
	if !argvReadbackMatches(expected, expected, true, scalar) {
		t.Fatal("exact argv was rejected")
	}
	if _, joined := inspectedExpectation(protocol.Request{InspectedArgv: expected}, nil); joined != "" {
		t.Fatal("parsed argv was joined into a command scalar")
	}
	if !argvReadbackMatches(expected, []string{"sh", "-c", scalar}, true, scalar) {
		t.Fatal("documented shell form was rejected")
	}
	if argvReadbackMatches(expected, []string{"sh", "-c", "/bin/grok"}, true, scalar) {
		t.Fatal("shortened shell form was accepted")
	}
	if argvReadbackMatches(expected, []string{"sh", "-c", "/bin/grok --model grok-4"}, true, "/bin/grok --model grok-4 ") {
		t.Fatal("a parse-equivalent wrapper was accepted")
	}
	if argvReadbackMatches(expected, []string{"sh", "-c", scalar}, false, scalar) {
		t.Fatal("fixed launch accepted a shell wrapper")
	}
	bracket := []string{"/bin/grok", "a]b"}
	if !argvReadbackMatches(bracket, []string{"sh", "-c", "/bin/grok a]b"}, true, "/bin/grok a]b") {
		t.Fatal("a literal closing bracket was refused")
	}
	empty := []string{"/bin/grok", ""}
	if !argvReadbackMatches(empty, []string{"sh", "-c", "/bin/grok ''"}, true, "/bin/grok ''") {
		t.Fatal("an empty argument was refused")
	}
	if argvReadbackMatches(bracket, []string{"sh", "-c", "/bin/grok a]b"}, true, "/bin/grok a]b ") {
		t.Fatal("a changed scalar was accepted")
	}
	substitution := "/bin/grok `sh payload`"
	if _, err := splitShellCommand(substitution); err == nil {
		t.Fatal("unquoted backtick command substitution was parsed")
	}
	if argvReadbackMatches([]string{"/bin/grok", "`sh", "payload`"}, []string{"sh", "-c", substitution}, true, substitution) {
		t.Fatal("unquoted backtick command substitution matched the verified launch")
	}
	singleQuoted := "/bin/grok '`sh payload`'"
	escaped := "/bin/grok \\" + "`sh payload" + "\\`"
	for _, literal := range []struct {
		scalar string
		argv   []string
	}{
		{singleQuoted, []string{"/bin/grok", "`sh payload`"}},
		{escaped, []string{"/bin/grok", "`sh", "payload`"}},
	} {
		split, err := splitShellCommand(literal.scalar)
		if err != nil || !argvEqual(split, literal.argv) {
			t.Fatalf("literal backtick scalar %q split as %#v: %v", literal.scalar, split, err)
		}
		if !argvReadbackMatches(literal.argv, []string{"sh", "-c", literal.scalar}, true, literal.scalar) {
			t.Fatalf("literal backtick scalar %q did not match the verified launch", literal.scalar)
		}
	}
	continued, err := splitShellCommand("/bin/grok \"a\\\nb\"")
	if err != nil || !argvEqual(continued, []string{"/bin/grok", "ab"}) {
		t.Fatalf("double-quoted backslash-newline continuation split as %#v: %v", continued, err)
	}
	for _, metachar := range []string{"$", "`", ";", "|", "&", "<", ">", "(", ")", "*", "?", "[", "~", "{", "}"} {
		if _, err := splitShellCommand("/bin/grok worker" + metachar + "payload"); err == nil {
			t.Fatalf("unquoted shell metacharacter %q was parsed", metachar)
		}
	}
}

func TestLegacyNamedReadbackRejectsUnquotedBacktick(t *testing.T) {
	t.Parallel()
	expected := []string{"worker", "`sh", "payload`"}
	scalar := "worker `sh payload`"
	wrapped := []string{"sh", "-c", scalar}
	if argvReadbackMatches(expected, wrapped, true, scalar) {
		t.Fatal("legacy named-template readback accepted unquoted backtick command substitution")
	}
	digest := store.CommandDigest(expected)
	if store.CommandDigestMatches(digest, commandForDigest(wrapped, true, scalar, expected)) {
		t.Fatal("legacy named-template digest accepted unquoted backtick command substitution")
	}
}

func TestWrappedReadbackMatchesThePrivateDigest(t *testing.T) {
	t.Parallel()
	expected := []string{"/bin/grok", "a]b"}
	scalar := "/bin/grok a]b"
	digest := store.CommandDigest(expected)
	if !originalCommandAgrees(expected, []string{"sh", "-c", scalar}, true, scalar, digest) {
		t.Fatal("a documented wrapper was refused")
	}
	if originalCommandAgrees(expected, []string{"sh", "-c", "/bin/grok other"}, true, scalar, digest) {
		t.Fatal("a changed scalar was accepted")
	}
	if store.CommandDigestMatches(digest, commandForDigest([]string{"sh", "-c", scalar}, true, "", nil)) {
		t.Fatal("a wrapper without the original scalar was accepted")
	}
	if argvEqual([]string{"a", "b"}, []string{"a\x00b"}) {
		t.Fatal("an embedded NUL compared equal")
	}
}

func TestManualGitLaunchUsesATaskWorktree(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v %s", strings.Join(args, " "), err, out)
		}
	}
	git(repo, "init")
	git(repo, "commit", "--allow-empty", "-m", "init")
	dir, err := os.MkdirTemp("/tmp", "sum-worktree-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.SetHelper(t.TempDir(), "", "")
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
	created := call(protocol.Request{Version: protocol.Version, Command: "create-task", Space: "work", RequestID: "create", Text: "Manual worker", Policy: "on-request"})
	if created.Error != "" || created.Task == nil {
		t.Fatalf("create: %+v", created)
	}
	started := call(protocol.Request{Version: protocol.Version, Command: "start-task", Space: "work", TaskID: created.Task.ID, RequestID: "test-start-task", ExpectedRevision: created.Task.Revision})
	if started.Error != "" {
		t.Fatalf("start: %+v", started)
	}
	launched := call(protocol.Request{Version: protocol.Version, Command: "launch-worker", Space: "work", TaskID: created.Task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: repo})
	if launched.Error != "" || launched.Task == nil || len(launched.Task.Intents) == 0 {
		t.Fatalf("launch: %+v", launched)
	}
	used := launched.Task.Intents[len(launched.Task.Intents)-1].Cwd
	if used == "" || used == repo {
		t.Fatalf("manual launch stayed in the shared worktree: %s", used)
	}
	top := exec.Command("git", "-C", used, "rev-parse", "--show-toplevel")
	top.Env = []string{"PATH=" + os.Getenv("PATH")}
	out, err := top.Output()
	if err != nil || strings.TrimSpace(string(out)) != used {
		t.Fatalf("prepared path is not its own worktree: %s %v %s", used, err, out)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	<-done
}
