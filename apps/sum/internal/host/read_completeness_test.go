package host

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

func TestRealLauncherReadRejectsIncompleteTerminalText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"false completeness", `{"text":"partial","complete":false,"how":"screen","why":"restored screen may be missing"}`, "restored screen may be missing"},
		{"missing completeness", `{"text":"partial","how":"screen"}`, "no completeness evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "hc")
			script := "#!/usr/bin/env python3\nimport sys\nsys.stdout.write(" + strconv.Quote(tc.body) + " + \"\\n\")\n"
			if err := exectest.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			text, err := realLauncher{bin: bin}.Read(context.Background(), "t3")
			if err == nil || text != "" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("incomplete CLI read produced text=%q error=%v, want %q", text, err, tc.want)
			}
		})
	}
}

func TestVerifiedSocketReadRejectsIncompleteTerminalText(t *testing.T) {
	for _, tc := range []struct {
		name     string
		override map[string]any
		want     string
	}{
		{name: "false completeness", override: map[string]any{"text": "partial", "complete": false, "how": "screen", "why": "restored screen may be missing"}, want: "restored screen may be missing"},
		{name: "missing completeness", override: map[string]any{"text": "partial", "how": "screen"}, want: "no completeness evidence"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core1, _, h, task, intent := verifiedControlFixture(t)
			core1.mu.Lock()
			core1.readResultOverride = tc.override
			core1.mu.Unlock()
			text, err := h.controlLauncher(task, intent).Read(context.Background(), "t3")
			if err == nil || text != "" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("incomplete verified-socket read produced text=%q error=%v, want %q", text, err, tc.want)
			}
			if got := core1.methodCount("terminal.read"); got != 1 {
				t.Fatalf("terminal.read count = %d", got)
			}
		})
	}
}

func TestScreenDecisionsRejectIncompleteVerifiedRead(t *testing.T) {
	core1, _, h, task, intent := verifiedControlFixture(t)
	h.SetScreenTiming(time.Millisecond, 50*time.Millisecond)
	core1.mu.Lock()
	core1.readResultOverride = map[string]any{
		"text":     "Workspace trust\n" + intent.Cwd + "\nYes, trust this directory y\n",
		"complete": false,
		"how":      "screen",
		"why":      "restored screen may be missing",
	}
	core1.mu.Unlock()
	launcher := h.controlLauncher(task, intent)
	if _, _, err := h.pollScreen(context.Background(), launcher, "t3", screenReady); err == nil || !strings.Contains(err.Error(), "restored screen may be missing") {
		t.Fatalf("pollScreen consumed an incomplete read: %v", err)
	}
	confirmed, err := h.confirmDirectoryTrust(context.Background(), launcher, "t3", intent.Cwd, "", false, nil)
	if err == nil || confirmed || !strings.Contains(err.Error(), "restored screen may be missing") {
		t.Fatalf("confirmDirectoryTrust consumed an incomplete read: confirmed=%v error=%v", confirmed, err)
	}
	if got := core1.methodCount("terminal.keys"); got != 0 {
		t.Fatalf("incomplete read injected terminal.keys count=%d", got)
	}
}

func TestFirstSendRejectsIncompleteTrustScreen(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-incomplete-read-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	coreDir := filepath.Join(dir, "core")
	if err = os.Mkdir(coreDir, 0700); err != nil {
		t.Fatal(err)
	}
	core := startSocketHCCore(t, coreDir)
	configureSocketCore(core, "core-one", "t3")
	h := authorityTestHost(t, dir, core.socket, "work-account")
	h.SetScreenTiming(time.Millisecond, 300*time.Millisecond)
	req, task := prepareAuthorityLaunch(t, h, dir, nil)
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err = h.launchWorker(ctx, req, now, "")
	if err != nil {
		t.Fatalf("launch for incomplete first-send read: %v", err)
	}
	intent := task.Intents[0]
	core.mu.Lock()
	core.readResultOverride = map[string]any{
		"text":     "Workspace trust\n" + intent.Cwd + "\nYes, trust this directory y\n",
		"complete": false,
		"how":      "screen",
		"why":      "restored screen may be missing",
	}
	core.mu.Unlock()
	if _, err = h.sendWorker(ctx, protocol.Request{Space: "work", TaskID: task.ID, Text: "payload"}, now); err == nil || !strings.Contains(err.Error(), "restored screen may be missing") {
		t.Fatalf("first send consumed an incomplete trust screen: %v", err)
	}
	if got := core.methodCount("terminal.keys"); got != 0 {
		t.Fatalf("incomplete trust screen injected terminal.keys count=%d", got)
	}
	if got := core.methodCount("terminal.send"); got != 0 {
		t.Fatalf("incomplete trust screen allowed terminal.send count=%d", got)
	}
}

func TestKillIfBoundRejectsInvalidPostKillResponse(t *testing.T) {
	mutateLabel := func(key, value string) func(map[string]any) map[string]any {
		return func(result map[string]any) map[string]any {
			labels, _ := result["labels"].(map[string]any)
			copied := copySocketParams(labels)
			if copied == nil {
				copied = map[string]any{}
			}
			copied[key] = value
			result["labels"] = copied
			return result
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*socketHCCore)
	}{
		{name: "malformed JSON", mutate: func(core *socketHCCore) { core.killMalformed = true }},
		{name: "null result", mutate: func(core *socketHCCore) { core.killNullResult = true }},
		{name: "wrong generated name", mutate: func(core *socketHCCore) {
			core.killResultMutate = func(result map[string]any) map[string]any {
				result["name"] = "sum-bbbbbbbbbbbbbbbbbbbbbbbbbb"
				return result
			}
		}},
		{name: "wrong task label", mutate: func(core *socketHCCore) { core.killResultMutate = mutateLabel("sum_task", "999") }},
		{name: "wrong attempt label", mutate: func(core *socketHCCore) { core.killResultMutate = mutateLabel("sum_attempt", "999") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newReadbackAuthorityFixture(t)
			fixture.core.observedArgv = []string{"unapproved-worker"}
			tc.mutate(fixture.core)
			err := fixture.host.publishPending(context.Background(), fixture.request, fixture.task, fixture.intent, 1700000000000)
			if err == nil || !strings.Contains(err.Error(), "launch refused: HC readback does not match the verified launch") {
				t.Fatalf("original inspection error was not preserved: %v", err)
			}
			if !strings.Contains(err.Error(), "verified containment failed") {
				t.Fatalf("invalid post-kill response was not surfaced as containment failure: %v", err)
			}
			if got := fixture.core.methodCount("terminal.kill"); got != 1 {
				t.Fatalf("terminal.kill count = %d", got)
			}
		})
	}
}
