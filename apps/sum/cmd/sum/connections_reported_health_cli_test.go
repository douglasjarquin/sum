package main

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// The functional review's F2 through the shipped CLI: an active connection
// whose renewed credential custody holds unverified, while the health write
// that would have said so was refused, lists and inspects as unverified,
// never ready.
func TestConnectionsListAndInspectReportAnUnverifiedCredentialOverReadyHealth(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "sum-reported-health-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("SUM_STATE_DIR", root)
	runtimeDir := filepath.Join(root, "sum", "runtime")
	if err = os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() {
		_ = h.Close()
		<-done
	}()
	cli := newCLIHarness(t)
	added := cli.runJSON("connections", "add", "--provider", "notion", "--server-url", "https://mcp.example.test/mcp", "--account-id", "acct-1", "--account-label", "Research", "--workspace-id", "ws-1", "--workspace-label", "Workspace")
	connectionID, _ := added["connection_id"].(string)
	accountEpoch, _ := added["account_epoch"].(string)
	if connectionID == "" || accountEpoch == "" {
		t.Fatalf("registration: %+v", added)
	}

	// Another handle on the host's runtime, as the host's own settlement
	// would leave it: custody holds a ready credential and the connection
	// is active with ready health.
	ctx := context.Background()
	custody, err := auth.OpenFileCustody(filepath.Join(runtimeDir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	key := auth.CredentialKey(connectionID, accountEpoch)
	credential := auth.Credential{AccessToken: "cli-access", RefreshToken: "cli-refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	if err = custody.Put(ctx, key, credential); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(filepath.Join(runtimeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	err = database.ActivateConnectionForEpoch(ctx, connectionID, accountEpoch, "oauth credential identity verified", time.Now().UnixMilli())
	if closeErr := database.Close(); err != nil || closeErr != nil {
		t.Fatalf("activate: %v %v", err, closeErr)
	}
	// The renewal stores its credential unverified, and the health write
	// that would say so is refused.
	dsn := url.URL{Scheme: "file", Path: filepath.Join(runtimeDir, "state.sqlite"), RawQuery: "_pragma=busy_timeout%285000%29"}
	raw, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err = raw.Exec(`CREATE TRIGGER refuse_unverified_health BEFORE UPDATE OF health_state ON connections WHEN NEW.health_state='unverified' BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	if err = custody.PutState(ctx, key, credential, auth.StateUnverified); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err = raw.QueryRow(`SELECT health_state FROM connections WHERE connection_id=?`, connectionID).Scan(&stored); err != nil || stored != auth.StateReady {
		t.Fatalf("setup: stored health %s %v", stored, err)
	}

	listed := cli.jsonList("connections", "list")
	if len(listed) != 1 {
		t.Fatalf("connections list --json: %v", listed)
	}
	if entry, _ := listed[0].(map[string]any); entry["status"] != store.ConnectionActive || entry["health_state"] != auth.StateUnverified || entry["health_reason"] != auth.IdentityUnverifiedReason {
		t.Fatalf("connections list --json reported %v", entry)
	}
	inspected := cli.runJSON("connections", "inspect", connectionID)
	if connection, _ := inspected["connection"].(map[string]any); connection["health_state"] != auth.StateUnverified || inspected["credential_state"] != auth.StateUnverified {
		t.Fatalf("connections inspect --json reported %v", inspected)
	}
	before := cli.out.Len()
	cli.run("connections", "list")
	cli.run("connections", "inspect", connectionID)
	text := cli.out.String()[before:]
	for _, want := range []string{"\tactive\thealth=unverified\t", "health: unverified " + auth.IdentityUnverifiedReason} {
		if !strings.Contains(text, want) {
			t.Fatalf("connections list and inspect output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "health=ready") || strings.Contains(text, "health: ready") {
		t.Fatalf("connections list or inspect printed ready health over an unverified credential:\n%s", text)
	}
}
