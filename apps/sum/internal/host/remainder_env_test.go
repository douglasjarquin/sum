package host

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/exectest"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
)

// envRecordingCheckout is a helper checkout whose resolver interpreter, found
// through PATH as the default invoker does, records its environment and
// answers with an empty completed envelope.
func envRecordingCheckout(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tools", "route"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools", "route", "discover.py"), []byte("# fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	captured := filepath.Join(t.TempDir(), "env.txt")
	script := "#!/bin/sh\n/usr/bin/env > '" + captured + "'\nprintf '%s' '{\"schema\":\"" + route.InvocationSchema + "\",\"state\":\"failed\",\"available\":false,\"exit_code\":2,\"output\":null,\"diagnostics\":[\"fixture\"]}'\n"
	if err := exectest.WriteFile(filepath.Join(bin, "python3"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return root, captured
}

// A Thread delegation's operation string is model-supplied data. One that
// equals the live-collection flag must not widen the resolver environment
// while the host has live collection off; the host-owned setting alone does.
func TestDelegationOperationShapedLikeLiveFlagKeepsTheResolverEnvironmentMinimal(t *testing.T) {
	t.Setenv("HOME", "/home/operator")
	t.Setenv("XDG_DATA_HOME", "/home/operator/.local/share")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, live := range []bool{false, true} {
		root, captured := envRecordingCheckout(t)
		h, err := Open(hostDir(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		h.SetHelper(root, "", "")
		if live {
			h.SetRemainder(filepath.Join(t.TempDir(), "remainder"))
		}
		ctx := context.Background()
		const now int64 = 1700000000000
		task, err := h.store.CreateTask(ctx, "work", "flag-shaped", "flag-shaped", "on-request", now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = startStoreTaskForTest(h.store, ctx, "work", task.ID, now); err != nil {
			t.Fatal(err)
		}
		_, _ = h.selectWorker(ctx, protocol.Request{Command: "select-worker", Space: "work", TaskID: task.ID, Role: "build", Cwd: t.TempDir(), Operation: "--remainder-live"}, now)
		raw, err := os.ReadFile(captured)
		if err != nil {
			t.Fatalf("the resolver was not invoked: %v", err)
		}
		forwarded := strings.Contains(string(raw), "HOME=/home/operator\n")
		if forwarded != live {
			t.Fatalf("live=%v: resolver HOME forwarded=%v\n%s", live, forwarded, raw)
		}
	}
}
