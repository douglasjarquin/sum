package tui

import (
	"context"
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// The functional review's F2 in the TUI: an active connection whose renewed
// credential custody holds unverified, while the health write that would
// have said so was refused, shows as unverified in the thread summary and on
// the Connections surface the host's snapshot feeds, never as ready.
func TestTUIShowsAnUnverifiedCredentialOverAStoredReadyHealth(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	connection, contradict := readyD2Connection(t, dir, socket)
	contradict()

	m := refreshD2Client(t, d2Client(socket, "work", filepath.Join(dir, "outbox")))
	m.width = 140
	thread := m.View().Content
	if want := "Connection " + connection.ConnectionID + " · notion · active · health unverified · Research"; !strings.Contains(thread, want) {
		t.Fatalf("thread summary missing %q:\n%s", want, thread)
	}
	m.surface = "Connections"
	m.selectedConnectionID = connection.ConnectionID
	surface := m.View().Content
	if !strings.Contains(surface, "status active · health unverified") || strings.Contains(surface, "health ready") {
		t.Fatalf("connections surface does not show the unverified credential:\n%s", surface)
	}
}

// readyD2Connection registers an active connection whose credential custody
// holds ready, with the store refusing every health write that records
// unverified. contradict then makes custody hold the credential unverified,
// as a renewal whose health write failed leaves it: the stored health still
// reads ready, and no store update says anything changed.
func readyD2Connection(t *testing.T, dir, socket string) (store.Connection, func()) {
	t.Helper()
	ctx := context.Background()
	registered, err := protocol.Call(ctx, socket, protocol.Request{Command: "register-connection", ConnectionSpec: &store.ConnectionSpec{Provider: "notion", AccountID: "acct-1", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "https://mcp.example.test/mcp", SupportedActions: []string{"notion.read_page"}, EventCapabilities: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	seedD2Credential(t, dir, connection)
	database, err := store.Open(filepath.Join(dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	err = database.ActivateConnectionForEpoch(ctx, connection.ConnectionID, connection.AccountEpoch, "oauth credential identity verified", time.Now().UnixMilli())
	if closeErr := database.Close(); err != nil || closeErr != nil {
		t.Fatalf("activate: %v %v", err, closeErr)
	}
	dsn := url.URL{Scheme: "file", Path: filepath.Join(dir, "state.sqlite"), RawQuery: "_pragma=busy_timeout%285000%29"}
	raw, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if _, err = raw.Exec(`CREATE TRIGGER refuse_unverified_health BEFORE UPDATE OF health_state ON connections WHEN NEW.health_state='unverified' BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	return connection, func() {
		t.Helper()
		custody, err := auth.OpenFileCustody(filepath.Join(dir, "custody"))
		if err != nil {
			t.Fatal(err)
		}
		key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
		record, err := custody.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if err = custody.PutState(ctx, key, record.Credential, auth.StateUnverified); err != nil {
			t.Fatal(err)
		}
		var stored string
		if err = raw.QueryRow(`SELECT health_state FROM connections WHERE connection_id=?`, connection.ConnectionID).Scan(&stored); err != nil || stored != auth.StateReady {
			t.Fatalf("setup: stored health %s %v", stored, err)
		}
	}
}
