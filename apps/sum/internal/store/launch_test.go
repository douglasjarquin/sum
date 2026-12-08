package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedIntentIsDurableBeforeDispatchAndBlocksReplacement(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Launch", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = s.StartTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{Profile: "codex-astra-62-med-fast", Harness: "codex", Argv: []string{"codex", "--no-daemon", "brief"}, Parentage: "qualified_parent", ParentAddress: "t1", Cwd: "/tmp/work"}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	seen, err := reader.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(seen.Intents) != 1 || seen.Intents[0].State != "dispatching" || seen.Intents[0].ID != intent.ID {
		t.Fatalf("intent was not committed before dispatch: %+v", seen.Intents)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, spec); err != ErrUnresolvedLaunch {
		t.Fatalf("second launch while dispatching: %v", err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "ambiguous"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, spec); err != ErrUnresolvedLaunch {
		t.Fatalf("replacement before reconcile: %v", err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, spec); err != ErrUnresolvedLaunch {
		t.Fatalf("replacement after a failed list: %v", err)
	}
	if err = s.ReconcileLaunch(ctx, intent.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if replacement.Ordinal != 2 {
		t.Fatalf("replacement ordinal: %+v", replacement)
	}
	if err = s.RecordLaunch(ctx, replacement.ID, LaunchRecord{Kind: "nonstart"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Harness: "codex", Profile: "pin", Argv: []string{"codex"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
		t.Fatalf("codex without --no-daemon: %v", err)
	}
}

func TestApprovedFinishedWriterCanBeReplacedWithoutALiveDuplicate(t *testing.T) {
	ctx := context.Background()
	s := openWork(t)
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Replace", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = s.StartTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: "/tmp/work"}
	first, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, first.ID, LaunchRecord{Kind: "started", Address: "t1"}); err != nil {
		t.Fatal(err)
	}
	if err = s.ApplyStatus(ctx, first.ID, true, "idle", true); err != nil {
		t.Fatal(err)
	}
	second, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, second.ID, LaunchRecord{Kind: "started", Address: "t2", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	seen, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Writer == nil || seen.Writer.Address != "t2" || !seen.Writer.Claimed || seen.Activity != "running" {
		t.Fatalf("replacement writer: %+v activity %s", seen.Writer, seen.Activity)
	}
	var claimed int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work_writers WHERE claimed=1`).Scan(&claimed); err != nil || claimed != 1 {
		t.Fatalf("claimed writers: %d %v", claimed, err)
	}
	if err = s.ReconcileLaunch(ctx, second.ID, true, []ListedTerminal{{Address: "t2", Name: "renamed", Live: false}}); err != nil {
		t.Fatal(err)
	}
	dead, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || dead.Writer == nil || dead.Writer.Claimed {
		t.Fatalf("finished terminal stayed claimed: %+v %v", dead.Writer, err)
	}
	unaddressed, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ReconcileLaunch(ctx, unaddressed.ID, true, []ListedTerminal{{Address: "gone", Name: unaddressed.Name, Live: false, TaskID: task.ID, Attempt: unaddressed.Ordinal}}); err != nil {
		t.Fatal(err)
	}
	finished, err := s.InspectTask(ctx, "work", task.ID, now)
	if err != nil || len(finished.Intents) == 0 {
		t.Fatal(err)
	}
	last := finished.Intents[len(finished.Intents)-1]
	if last.State == "reconciled_nonstart" || last.Address != "gone" || last.Outcome != "finished" {
		t.Fatalf("finished unaddressed launch: %+v", last)
	}
}

func TestApprovedRestartKeepsOneWriter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := int64(1_700_000_000_000)
	task, err := s.CreateTask(ctx, "work", "create", "Restart", "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = s.StartTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{Profile: "devin-swe2-high", Harness: "devin", Argv: []string{"devin", "--permission-mode", "dangerous"}, Parentage: "outlive_parent", ParentAddress: "t1", Cwd: "/tmp/work"}
	intent, err := s.BeginLaunch(ctx, "work", task.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordLaunch(ctx, intent.ID, LaunchRecord{Kind: "started", Address: "t9", Host: "local"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	seen, err := reopened.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Writer == nil || !seen.Writer.Claimed || seen.Writer.Address != "t9" || seen.Intents[0].ID != intent.ID {
		t.Fatalf("restart lost the writer: %+v %+v", seen.Writer, seen.Intents)
	}
	if _, err = reopened.BeginLaunch(ctx, "work", task.ID, spec); err != ErrWriterClaimed {
		t.Fatalf("second writer after restart: %v", err)
	}
	if err = reopened.ReconcileLaunch(ctx, intent.ID, true, []ListedTerminal{{Address: "t9", Name: intent.Name, Live: true}}); err != nil {
		t.Fatal(err)
	}
	again, err := reopened.InspectTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if again.Writer == nil || again.Writer.Address != "t9" || !again.Writer.Claimed {
		t.Fatalf("reconcile replaced the writer: %+v", again.Writer)
	}
	var claimed int
	if err = reopened.db.QueryRow(`SELECT COUNT(*) FROM work_writers WHERE claimed=1`).Scan(&claimed); err != nil || claimed != 1 {
		t.Fatalf("claimed writers: %d %v", claimed, err)
	}
}

// Issue #432 section 3 and docs/routing.md: a launch names the harness, a path or env wrapper for it, or its verified template, and Codex includes --no-daemon.
func TestApprovedLaunchArgvNamesTheHarnessOrVerifiedTemplate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	templates := filepath.Join(dir, "herdr-core", "templates")
	if err := os.MkdirAll(templates, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, command string) {
		t.Helper()
		body := "---\nname: " + name + "\ncommand: " + command + "\n---\n"
		if err := os.WriteFile(filepath.Join(templates, name+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("codex-pin", "/opt/codex/bin/codex --no-daemon")
	write("codex-open", "/opt/codex/bin/codex")
	write("devin-pin", "/opt/devin/bin/devin --model swe")
	write("grok-pin", "/opt/homebrew/bin/grok --model grok-4.7")
	if err := os.WriteFile(filepath.Join(templates, "alias.md"), []byte("---\ncommand: other --model swe\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(templates, "devin-plain.md"), []byte("---\ncommand: \"/opt/devin/bin/devin --model swe\"\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	harnesses := []string{"codex", "devin", "grok"}
	for _, harness := range harnesses {
		for _, daemon := range []bool{true, false} {
			argvTail := []string(nil)
			if daemon {
				argvTail = []string{"--no-daemon"}
			}
			forms := [][]string{
				append([]string{harness}, argvTail...),
				append([]string{"/opt/" + harness + "/bin/" + harness}, argvTail...),
				append([]string{"/usr/bin/env", "-u", "FOO", "BAR=", "/opt/" + harness + "/bin/" + harness}, argvTail...),
			}
			wantAccept := harness != "codex" || daemon
			for _, argv := range forms {
				err := validateLaunch(LaunchSpec{Profile: "pin", Harness: harness, Argv: argv, Parentage: "no_parent", Cwd: "/tmp/work"})
				if wantAccept && err != nil {
					t.Fatalf("argv %v: %v", argv, err)
				}
				if !wantAccept && !errors.Is(err, ErrLaunchRefused) {
					t.Fatalf("argv %v accepted: %v", argv, err)
				}
			}
			err := validateLaunch(LaunchSpec{Profile: "pin", Harness: harness, Argv: append([]string{"/usr/bin/true"}, argvTail...), Parentage: "no_parent", Cwd: "/tmp/work"})
			if !errors.Is(err, ErrLaunchRefused) {
				t.Fatalf("other executable accepted for %s: %v", harness, err)
			}
		}
		profile := harness + "-pin"
		err := validateLaunch(LaunchSpec{Profile: profile, Harness: harness, Argv: []string{profile}, Parentage: "no_parent", Cwd: "/tmp/work"})
		if harness == "codex" {
			if err != nil {
				t.Fatal(err)
			}
			if err = validateLaunch(LaunchSpec{Profile: "codex-open", Harness: "codex", Argv: []string{"codex-open"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
				t.Fatalf("codex template without --no-daemon: %v", err)
			}
		} else if err != nil {
			t.Fatalf("template %s: %v", profile, err)
		}
		if err = validateLaunch(LaunchSpec{Profile: "missing-pin", Harness: harness, Argv: []string{"missing-pin"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
			t.Fatalf("missing template accepted for %s", harness)
		}
		if err = validateLaunch(LaunchSpec{Profile: "alias", Harness: harness, Argv: []string{"alias"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
			t.Fatalf("mismatched template name accepted for %s", harness)
		}
	}
	if err := validateLaunch(LaunchSpec{Profile: "devin-pin", Harness: "grok", Argv: []string{"devin-pin"}, Parentage: "no_parent", Cwd: "/tmp/work"}); !errors.Is(err, ErrLaunchRefused) {
		t.Fatalf("template harness mismatch: %v", err)
	}
	if err := validateLaunch(LaunchSpec{Profile: "devin-plain", Harness: "devin", Argv: []string{"devin-plain"}, Parentage: "no_parent", Cwd: "/tmp/work"}); err != nil {
		t.Fatalf("template without a name key: %v", err)
	}
	refused := []LaunchSpec{
		{Profile: "pin", Harness: "devin", Argv: []string{"FOO=bar", "devin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "pin", Harness: "devin", Argv: []string{"/usr/bin/env", "-i", "devin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "pin", Harness: "devin", Argv: []string{"/usr/bin/env", "HC_TERMINAL_ID=other", "devin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "pin", Harness: "devin", Argv: []string{"/usr/bin/env", "-u", "HC_SCOPE", "devin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "devin-pin", Harness: "devin", Argv: []string{"/usr/bin/env", "FOO=bar", "devin-pin"}, Parentage: "no_parent", Cwd: "/tmp/work"},
		{Profile: "pin", Harness: "codex", Argv: []string{"--no-daemon", "codex"}, Parentage: "no_parent", Cwd: "/tmp/work"},
	}
	for _, spec := range refused {
		if err := validateLaunch(spec); !errors.Is(err, ErrLaunchRefused) {
			t.Fatalf("argv %v accepted: %v", spec.Argv, err)
		}
	}
}
