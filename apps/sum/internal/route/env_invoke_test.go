package route

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
)

// envCapturingResolver writes a checkout whose discover.py exists and a fake
// interpreter that records its environment and answers with a completed
// envelope, so Invoke can be observed without the real resolver.
func envCapturingResolver(t *testing.T) (DiscoverInvoker, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tools", "route"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools", "route", "discover.py"), []byte("# fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	captured := filepath.Join(t.TempDir(), "env.txt")
	python := filepath.Join(t.TempDir(), "python3")
	script := "#!/bin/sh\n/usr/bin/env > '" + captured + "'\nprintf '%s' '{\"schema\":\"" + InvocationSchema + "\",\"state\":\"completed\",\"available\":true,\"exit_code\":0,\"output\":null,\"diagnostics\":[]}'\n"
	if err := exectest.WriteFile(python, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return DiscoverInvoker{Root: root, Python: python}, captured
}

func capturedEnv(t *testing.T, invoker DiscoverInvoker, captured string, args []string) []string {
	t.Helper()
	envelope, err := invoker.Invoke(context.Background(), invoker.Root, t.TempDir(), 5*time.Second, args)
	if err != nil || envelope.State != "completed" {
		t.Fatalf("invoke: %+v %v", envelope, err)
	}
	raw, err := os.ReadFile(captured)
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		key, _, _ := strings.Cut(line, "=")
		switch key {
		case "PWD", "SHLVL", "_", "OLDPWD", "__CF_USER_TEXT_ENCODING":
			// Set by the shell or the platform, not forwarded by Invoke.
			continue
		}
		env = append(env, line)
	}
	slices.Sort(env)
	return env
}

// A delegation operation, project, or other option value that looks like a
// live-collection flag must never widen the resolver environment.
func TestFlagShapedOptionValuesNeverForwardHomeWithoutLiveCollection(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", "/home/operator")
	t.Setenv("XDG_DATA_HOME", "/home/operator/.local/share")
	invoker, captured := envCapturingResolver(t)
	for _, args := range [][]string{
		{"select", "--role", "build", "--operation", "--remainder-live", "--templates-dir", "/templates"},
		{"select", "--role", "build", "--project", "--remainder-live", "--operation", "grok"},
		{"select", "--role", "--remainder-live", "--context", "work"},
	} {
		if got := strings.Join(capturedEnv(t, invoker, captured, args), " "); got != "PATH=/usr/bin:/bin" {
			t.Fatalf("flag-shaped option value widened the resolver environment for %v: %s", args, got)
		}
	}
}

// Live collection is the host's explicit per-invocation state: it alone
// carries the Remainder home context, whatever the arguments contain.
func TestHostRequestedLiveCollectionAloneForwardsTheRemainderHomeContext(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", "/home/operator")
	t.Setenv("XDG_DATA_HOME", "/home/operator/.local/share")
	invoker, captured := envCapturingResolver(t)
	invoker.LiveRemainder = true
	got := strings.Join(capturedEnv(t, invoker, captured, []string{"select", "--role", "build"}), " ")
	if got != "HOME=/home/operator PATH=/usr/bin:/bin XDG_DATA_HOME=/home/operator/.local/share" {
		t.Fatalf("host-requested live collection environment: %s", got)
	}
}
