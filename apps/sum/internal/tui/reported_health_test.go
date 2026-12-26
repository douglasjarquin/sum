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

// TestTUIReportsConnectionHealthFromCustody runs its steps in order against
// one host, so it starts one host rather than one for each step. Each step
// reads the host through its own client model, so no step sees another's
// model state; a step runs only if every earlier one passed, since each
// relies on the custody state the earlier ones left. The read-order cases
// share the host but not its connections, so they run whatever the steps
// found.
func TestTUIReportsConnectionHealthFromCustody(t *testing.T) {
	dir, h, done := startD2Host(t)
	defer func() { stopD2Host(t, h, done) }()
	reads := newReadFixture(t, dir)
	defer t.Run("ConnectionReadsApplyInHostOrder", func(t *testing.T) { connectionReadsApplyInHostOrder(t, reads) })
	socket := filepath.Join(dir, "host.sock")
	connection, contradict := readyD2Connection(t, dir, socket)
	// An inspection read while custody holds the first account epoch's
	// credential ready, applied only by the last step, after a replacement.
	_, inspect := refreshD2Client(t, d2Client(socket, "work", filepath.Join(dir, "outbox"))).wantRead(readInspection, connection.ConnectionID)
	earlier := inspect()

	// The fourth review's TUI finding: a client that inspected a connection
	// while its credential was ready, and then takes a fresh snapshot that
	// reports the credential unverified, never shows the earlier inspection's
	// ready custody state beside it.
	if !t.Run("NeverShowsAnEarlierInspectionBesideAFresherSnapshot", func(t *testing.T) {
		m := refreshD2Client(t, d2Client(socket, "work", filepath.Join(dir, "outbox")))
		m.width = 140
		m.surface = "Connections"
		m.selectedConnectionID = connection.ConnectionID
		m, inspect := m.wantRead(readInspection, connection.ConnectionID)
		m = driveD2Response(t, m, inspect)
		if row := selectedRow(t, m, connection); !strings.Contains(row, "status active · health ready") || custodyLine(m) != "Credential custody state ready" {
			t.Fatalf("setup: the inspection does not show the ready credential:\n%s", m.View().Content)
		}

		contradict()
		for _, replace := range []struct {
			name string
			kind readKind
		}{
			{"snapshot", readSnapshot},
			{"connection list", readList},
		} {
			inspected, inspect := m.wantRead(readInspection, connection.ConnectionID)
			inspected = driveD2Response(t, inspected, inspect)
			if row := selectedRow(t, inspected, connection); !strings.Contains(row, "status active · health unverified") || custodyLine(inspected) != "Credential custody state unverified" {
				t.Fatalf("setup: a fresh inspection does not show the unverified credential:\n%s", inspected.View().Content)
			}
			// The replacement starts from m, which shows the ready custody,
			// and the screen is checked as the replacement alone leaves it,
			// before the inspection it asks for again is answered.
			fresh, read := m.wantRead(replace.kind, "")
			next, reinspect := fresh.Update(read())
			fresh = next.(model)
			surface := fresh.View().Content
			if row := selectedRow(t, fresh, connection); !strings.Contains(row, "status active · health unverified") {
				t.Fatalf("the fresh %s does not show the unverified credential on the connection's row: %q\n%s", replace.name, row, surface)
			}
			if strings.Contains(surface, "health ready") || strings.Contains(surface, "Credential custody state ready") {
				t.Fatalf("after a fresh %s the surface still shows the earlier inspection's ready credential:\n%s", replace.name, surface)
			}
			if custody := custodyLine(fresh); custody != "Credential custody state unknown (reading)" {
				t.Fatalf("after a fresh %s the custody line is %q, want it read again", replace.name, custody)
			}
			// The inspection read again then shows the custody state the
			// credential now holds.
			if refreshed := custodyLine(settleReads(t, fresh, reinspect)); refreshed != "Credential custody state unverified" {
				t.Fatalf("after a fresh %s the inspection read again shows %q", replace.name, refreshed)
			}
		}
	}) {
		return
	}

	// The functional review's F2 in the TUI: an active connection whose
	// renewed credential custody holds unverified, while the health write that
	// would have said so was refused, shows as unverified in the thread
	// summary and on the Connections surface the host's snapshot feeds, never
	// as ready.
	if !t.Run("ShowsAnUnverifiedCredentialOverAStoredReadyHealth", func(t *testing.T) {
		m := refreshD2Client(t, d2Client(socket, "work", filepath.Join(dir, "outbox")))
		m.width = 140
		thread := m.View().Content
		if want := "Connection " + connection.ConnectionID + " · notion · active · health unverified · Research"; !strings.Contains(thread, want) {
			t.Fatalf("thread summary missing %q:\n%s", want, thread)
		}
		m.surface = "Connections"
		m.selectedConnectionID = connection.ConnectionID
		surface := m.View().Content
		if row := selectedRow(t, m, connection); !strings.Contains(row, "status active · health unverified") || strings.Contains(surface, "health ready") {
			t.Fatalf("connections surface does not show the unverified credential on the connection's row: %q\n%s", row, surface)
		}
	}) {
		return
	}

	// An inspection of a connection's earlier account epoch is never applied
	// to the connection at its current epoch: not when it arrives after the
	// snapshot that showed the replacement, and not to a client that shows
	// the current epoch however it came to.
	t.Run("NeverAppliesAnInspectionOfAnEarlierAccountEpoch", func(t *testing.T) {
		m := refreshD2Client(t, d2Client(socket, "work", filepath.Join(dir, "outbox")))
		if inspected, ok := earlier.(response); !ok || inspected.value.Connection == nil || inspected.value.Connection.AccountEpoch != connection.AccountEpoch {
			t.Fatalf("setup: the inspection is %+v", earlier)
		}
		replacement := store.ConnectionSpec{Provider: "notion", AccountID: "acct-2", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "https://mcp.example.test/mcp", SupportedActions: []string{"notion.read_page"}, EventCapabilities: []string{}}
		if _, err := protocol.Call(context.Background(), socket, protocol.Request{Command: "replace-connection-account", ConnectionID: connection.ConnectionID, ConnectionSpec: &replacement}); err != nil {
			t.Fatal(err)
		}
		m = refreshD2Client(t, m)
		m.selectedConnectionID = connection.ConnectionID
		current := m.selectedConnection()
		if current == nil || current.ConnectionID != connection.ConnectionID || current.AccountEpoch == connection.AccountEpoch {
			t.Fatalf("setup: the snapshot shows %+v, want the replaced epoch", current)
		}
		shown := d2Client(socket, "work", filepath.Join(dir, "outbox"))
		shown.connections = []store.Connection{*current}
		for name, client := range map[string]model{"after the snapshot": m, "with the current epoch shown": shown} {
			client.width = 200
			client.surface = "Connections"
			client.selectedConnectionID = connection.ConnectionID
			// The earlier inspection arrives as the answer to an inspection
			// in flight, the only answer the client applies.
			client, _ = client.wantRead(readInspection, connection.ConnectionID)
			held := earlier.(response)
			held.readToken = client.reads.token
			next, _ := client.Update(held)
			after := next.(model)
			surface := after.View().Content
			row := selectedRow(t, after, connection)
			if shownEpoch := after.selectedConnection().AccountEpoch; shownEpoch != current.AccountEpoch || !strings.Contains(row, "status "+current.Status+" · health "+current.HealthState) || !strings.HasSuffix(row, "epoch "+current.AccountEpoch) || strings.Contains(surface, "health ready") || strings.Contains(surface, "Credential custody state ready") {
				t.Fatalf("%s the earlier epoch's inspection replaced the current one (shown epoch %s):\n%s", name, shownEpoch, surface)
			}
		}
	})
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
