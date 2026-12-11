package host

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func worktreeAcceptanceRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com",
			"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v %s", strings.Join(args, " "), err, out)
		}
	}
	runGit("init")
	runGit("commit", "--allow-empty", "-m", "init")
	canonical, err := canonicalPath(repo)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func worktreeAcceptanceHost(t *testing.T) (*Host, *scriptedLauncher, string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sum-wtree-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h, err := Open(filepath.Join(dir, "rt"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	helper := t.TempDir()
	h.SetHelper(helper, "", "")
	launcher := &scriptedLauncher{t: t, dir: h.runtimeDir, listOK: true}
	h.SetLauncher(launcher)
	return h, launcher, helper
}

func startWorktreeAcceptanceTask(t *testing.T, h *Host, title string) store.WorkTask {
	t.Helper()
	ctx := context.Background()
	const now int64 = 1700000000000
	task, err := h.store.CreateTask(ctx, "work", "create-"+title, title, "on-request", now)
	if err != nil {
		t.Fatal(err)
	}
	task, err = h.store.StartTask(ctx, "work", task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func launchUnselectedWorktree(t *testing.T, h *Host, task store.WorkTask, repo string) (store.WorkTask, error) {
	t.Helper()
	return h.launchWorker(context.Background(), protocol.Request{Space: "work", TaskID: task.ID, Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: repo}, 1700000000000)
}

func TestIsolatedFallbackLaunchesOnlyInPreparedTaskWorktree(t *testing.T) {
	repo := worktreeAcceptanceRepo(t)
	h, launcher, _ := worktreeAcceptanceHost(t)
	task := startWorktreeAcceptanceTask(t, h, "Isolated fallback success")
	launched, err := launchUnselectedWorktree(t, h, task, repo)
	if err != nil {
		t.Fatalf("isolated fallback launch: %v", err)
	}
	if launched.Writer == nil || !launched.Writer.Claimed || len(launched.Intents) != 1 {
		t.Fatalf("isolated fallback writer: %+v", launched)
	}
	expected, err := h.taskWorktreePath("work", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	expected, err = canonicalPath(expected)
	if err != nil {
		t.Fatal(err)
	}
	intent := launched.Intents[0]
	if intent.Cwd != expected || intent.Cwd == repo || cwdFromArgs(launcher.args) != expected {
		t.Fatalf("launch did not stay in the prepared task worktree: intent=%q args=%q want=%q", intent.Cwd, cwdFromArgs(launcher.args), expected)
	}
	out, err := exec.Command("git", "-C", intent.Cwd, "rev-parse", "--show-toplevel").Output()
	if err != nil || strings.TrimSpace(string(out)) != intent.Cwd {
		t.Fatalf("prepared launch path is not its own Git worktree: %q %v %s", intent.Cwd, err, out)
	}
}

func TestIsolatedFallbackRefusesPresentHelperHoldGitFailureAndEnrollment(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, h *Host, helper, repo string, task store.WorkTask)
		want    string
	}{
		{name: "helper artifact present", want: "shared admission namespace", prepare: func(t *testing.T, h *Host, helper, repo string, task store.WorkTask) {
			artifact := filepath.Join(helper, "tools", "route", "target", "release", "sum-route")
			if err := os.MkdirAll(filepath.Dir(artifact), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(artifact, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "checkout-wide hold", want: "shared admission namespace", prepare: func(t *testing.T, h *Host, helper, repo string, task store.WorkTask) {
			other := startWorktreeAcceptanceTask(t, h, "hold owner")
			prepared, err := h.taskWorktreePath("work", task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.MkdirAll(filepath.Dir(prepared), 0o700); err != nil {
				t.Fatal(err)
			}
			parent, err := filepath.EvalSymlinks(filepath.Dir(prepared))
			if err != nil {
				t.Fatal(err)
			}
			prepared = filepath.Join(parent, filepath.Base(prepared))
			attempt, err := json.Marshal(map[string]string{"checkout": prepared})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = h.store.SaveSelection(context.Background(), "work", other.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", HelperState: "completed", ReservationID: "rsv-hold", ReservationState: "reserved", AdmissionAttempt: string(attempt), Text: "checkout hold"}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "git inspection failure", want: "not resolvable", prepare: func(t *testing.T, h *Host, helper, repo string, task store.WorkTask) {
			t.Setenv("PATH", t.TempDir())
		}},
		{name: "helper disappears after enrollment", want: "admission helper is absent", prepare: func(t *testing.T, h *Host, helper, repo string, task store.WorkTask) {
			artifact := filepath.Join(helper, "tools", "route", "target", "release", "sum-route")
			if err := os.MkdirAll(filepath.Dir(artifact), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(artifact, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			other := startWorktreeAcceptanceTask(t, h, "enrollment owner")
			namespace := t.TempDir()
			attempt, err := json.Marshal(map[string]string{"checkout": repo, "namespace": namespace})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = h.store.SaveSelection(context.Background(), "work", other.ID, store.Selection{Role: "worker", State: "completed", Template: "pin", HelperState: "completed", Coordination: namespace, ReservationID: "rsv-enrolled", ReservationState: "reserved", AdmissionAttempt: string(attempt), Text: "checkout enrollment"}); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(artifact); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := worktreeAcceptanceRepo(t)
			h, launcher, helper := worktreeAcceptanceHost(t)
			task := startWorktreeAcceptanceTask(t, h, "Isolated fallback adverse")
			if tc.prepare != nil {
				tc.prepare(t, h, helper, repo, task)
			}
			launched, err := launchUnselectedWorktree(t, h, task, repo)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("adverse isolated fallback error=%v want substring %q", err, tc.want)
			}
			if len(launcher.args) != 0 {
				t.Fatalf("adverse fallback reached HC: %+v", launcher.args)
			}
			seen, inspectErr := h.store.InspectTask(context.Background(), "work", task.ID, 1700000000000)
			if inspectErr != nil {
				t.Fatal(inspectErr)
			}
			if seen.Writer != nil && seen.Writer.Claimed {
				t.Fatalf("adverse fallback claimed a writer: %+v", seen.Writer)
			}
			_ = launched
		})
	}
}
