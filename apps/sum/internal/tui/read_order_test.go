package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// connectionReadsApplyInHostOrder reproduces each interleaving the
// independent reviews found, against the local host f was made for, which
// TestTUIReportsConnectionHealthFromCustody shares with it so the package
// starts one host for both. Every subtest uses its own client model and its
// own connections, so no subtest depends on another's state or on the
// host's other connections. A test decides when the host reads each request
// by when it runs the request's command, and delivers the responses in the
// order it chooses; it never waits.
func connectionReadsApplyInHostOrder(t *testing.T, f readFixture) {
	// Reviews 5 and 6: an answer to a read the host served before a custody
	// change, delivered after the answer to a read it served after the
	// change, must not bring back the ready credential. Review 5 delivered an
	// inspection after a fresher snapshot; review 6 let an inspection sent
	// after a snapshot be read before it.
	ready := f.ready
	for _, pair := range []struct {
		name          string
		first, second readKind
	}{
		{"InspectionThenSnapshot", readInspection, readSnapshot},
		{"SnapshotThenInspection", readSnapshot, readInspection},
		{"InspectionThenList", readInspection, readList},
		{"ListThenInspection", readList, readInspection},
		{"SnapshotThenList", readSnapshot, readList},
		{"ListThenSnapshot", readList, readSnapshot},
	} {
		for _, firstReadsEarly := range []bool{true, false} {
			name := pair.name + "/SecondReadFirst"
			if firstReadsEarly {
				name = pair.name + "/FirstReadFirst"
			}
			t.Run(name, func(t *testing.T) {
				f.setCustody(t, ready, auth.StateReady)
				m := f.client(t, ready)
				m, first := m.wantRead(pair.first, ready.ConnectionID)
				m, second := m.wantRead(pair.second, ready.ConnectionID)
				var early, late tea.Msg
				if firstReadsEarly {
					early = first()
					f.setCustody(t, ready, auth.StateUnverified)
					if second != nil {
						late = second()
					}
				} else {
					if second != nil {
						early = second()
					}
					f.setCustody(t, ready, auth.StateUnverified)
					late = first()
				}
				// The answer the host read after the change arrives first.
				m = deliver(t, m, late)
				m = deliver(t, m, early)
				if row := selectedRow(t, m, ready); !strings.Contains(row, "health unverified") {
					t.Fatalf("the connection does not show the credential custody holds unverified: %q", row)
				}
				if custody := custodyLine(m); strings.HasSuffix(custody, " ready") {
					t.Fatalf("the earlier answer's ready custody state came back: %q", custody)
				}
			})
		}
	}

	// Review 6's P3: after a snapshot failed right after a reconnection,
	// the next poll reads the connection rows again, as a background list,
	// not the snapshot, and once the list is applied the poll after it asks
	// for nothing.
	t.Run("ReadsTheRowsAgainAfterAFailedReconnectionSnapshot", func(t *testing.T) {
		connection := f.connection(t, false)
		m := f.client(t, connection)
		m = f.failPoll(t, m)
		m, read := pollReads(t, m, m.poll()())
		if read == nil {
			t.Fatal("setup: the poll after the reconnection asked for no snapshot")
		}
		locked, ok := read().(response)
		if !ok || locked.command != "snapshot" {
			t.Fatalf("setup: the reconnection read is %+v", locked)
		}
		locked.value, locked.err = protocol.Response{}, &protocol.Rejection{Message: "database is locked"}
		m = deliver(t, m, locked)
		m, read = pollReads(t, m, m.poll()())
		if read == nil || !m.reads.inFlight || m.reads.inFlightKind != readList || m.reads.inFlightOrigin != readBackground {
			t.Fatalf("the poll after a failed reconnection snapshot did not read the rows again (reads %+v)", m.reads)
		}
		m = settleReads(t, m, read)
		if row := selectedRow(t, m, connection); !strings.Contains(row, "status "+connection.Status) || strings.Contains(m.View().Content, "Connections as last read") {
			t.Fatalf("the rows read after the failed snapshot are not shown as current: %q\n%s", row, m.View().Content)
		}
		if _, read = pollReads(t, m, m.poll()()); read != nil {
			t.Fatal("the poll after an applied list asked for another read")
		}
	})

	// Review 3 of the ordered reads, P2 5: a custody-only change, which
	// writes no row and sends no store update, is shown by a successful
	// inspection of that connection, with no snapshot or list.
	t.Run("ShowsACustodyOnlyChangeAfterAnInspection", func(t *testing.T) {
		connection := f.ready
		f.setCustody(t, connection, auth.StateReady)
		m := f.client(t, connection)
		m, inspect := m.wantRead(readInspection, connection.ConnectionID)
		m = settleReads(t, m, inspect)
		if row := selectedRow(t, m, connection); !strings.Contains(row, "health ready") || custodyLine(m) != "Credential custody state ready" {
			t.Fatalf("setup: the ready connection shows %q, %q", row, custodyLine(m))
		}
		f.setCustody(t, connection, auth.StateUnverified)
		lastRows := m.reads.lastRows
		m, inspect = m.wantRead(readInspection, connection.ConnectionID)
		m = settleReads(t, m, inspect)
		if m.reads.lastRows != lastRows {
			t.Fatal("setup: the inspection read the rows again")
		}
		if row := selectedRow(t, m, connection); !strings.Contains(row, "health unverified") || custodyLine(m) != "Credential custody state unverified" {
			t.Fatalf("the inspection after a custody-only change shows %q, %q", row, custodyLine(m))
		}
	})

	// Review 7: a grant list the host read before a revocation the client
	// made, delivered after the revocation's answer, must not leave the grant
	// shown unrevoked.
	t.Run("ShowsALocalRevocationOverAnEarlierGrantList", func(t *testing.T) {
		connection := f.connection(t, false)
		grant := f.grant(t, connection)
		m := f.client(t, connection)
		m, grants := m.wantRead(readGrants, connection.ConnectionID)
		held := grants()
		m, revoke := m.submitRequest(protocol.Request{Command: "revoke-connection-grant", Space: "work", RequestID: "revoke-" + grant.GrantID, GrantID: grant.GrantID}, false)
		next, afterRevoke := m.Update(revoke())
		m = next.(model)
		next, afterHeld := m.Update(held)
		m = settleReads(t, next.(model), afterHeld)
		m = settleReads(t, m, afterRevoke)
		if line := grantLine(m, grant); !strings.HasPrefix(line, "Grant revoked ") {
			t.Fatalf("the grant the client revoked is shown as %q", line)
		}
	})

	// Review 7: asking for one connection's grants while a snapshot that
	// changes another's status is in flight shows the requested grants on
	// the requested connection, and never shows one connection's grants on
	// another's row.
	t.Run("ShowsGrantsOnlyOnTheConnectionTheyBelongTo", func(t *testing.T) {
		first, second := f.connection(t, false), f.connection(t, false)
		firstGrant, secondGrant := f.grant(t, first), f.grant(t, second)
		m := f.client(t, first)
		m, grants := m.wantRead(readGrants, first.ConnectionID)
		m = settleReads(t, m, grants)
		if grantLine(m, firstGrant) == "" {
			t.Fatalf("setup: the focused connection's grant is not shown:\n%s", m.View().Content)
		}
		m, snapshot := m.wantRead(readSnapshot, "")
		if _, err := protocol.Call(context.Background(), f.socket, protocol.Request{Command: "pause-connection", ConnectionID: first.ConnectionID}); err != nil {
			t.Fatal(err)
		}
		m, grants = m.wantRead(readGrants, second.ConnectionID)
		answered := snapshot()
		var secondGrants tea.Msg
		if grants != nil {
			secondGrants = grants()
		}
		m = deliver(t, m, answered)
		m = deliver(t, m, secondGrants)
		m.selectedConnectionID = second.ConnectionID
		if line := grantLine(m, secondGrant); line == "" {
			t.Fatalf("the requested connection's grant is not shown on it:\n%s", m.View().Content)
		}
		if line := grantLine(m, firstGrant); line != "" {
			t.Fatalf("another connection's grant is shown on the requested one: %q", line)
		}
		m.selectedConnectionID = first.ConnectionID
		if line := grantLine(m, secondGrant); line != "" {
			t.Fatalf("the requested connection's grant is shown on another connection: %q", line)
		}
	})

	// Reviews 7 and 9: an inspection in flight when the host is lost is
	// discarded. Its answer, delivered after the poll that finds the host,
	// shows no custody state, and the recovery snapshot that waited behind
	// it reads the inspection again, which does.
	t.Run("ReadsAnInspectionAgainAfterALossDiscardsIt", func(t *testing.T) {
		connection := f.reconnecting
		f.setCustody(t, connection, auth.StateReady)
		m := f.client(t, connection)
		m, inspection := m.wantRead(readInspection, connection.ConnectionID)
		if inspection == nil {
			t.Fatal("setup: the inspection was not sent")
		}
		held := inspection()
		if m = f.failPoll(t, m); !m.reads.inFlight || m.reads.inFlightKind != readInspection || !m.reads.discard {
			t.Fatalf("the loss did not discard the inspection in flight (reads %+v)", m.reads)
		}
		m, recovery := pollReads(t, m, m.poll()())
		if recovery != nil || !m.reads.wanted[readSnapshot] {
			t.Fatalf("the recovery snapshot is not waiting behind the discarded inspection (reads %+v)", m.reads)
		}
		next, recovery := m.Update(held)
		if m = next.(model); custodyLine(m) != "Credential custody state unknown (inspect connection)" || m.reads.wanted[readInspection] {
			t.Fatalf("the discarded inspection was applied or asked for again: custody %q (reads %+v)", custodyLine(m), m.reads)
		}
		if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
			t.Fatalf("the discarded answer did not send the recovery snapshot (reads %+v)", m.reads)
		}
		m = settleReads(t, m, recovery)
		if custody := custodyLine(m); custody != "Credential custody state ready" {
			t.Fatalf("after the recovery snapshot the inspection the operator asked for shows %q:\n%s", custody, m.View().Content)
		}
	})

	// A grant revoked outside the client, as `sum connections` does, sends
	// a store update; the snapshot it causes reads the shown grants again.
	t.Run("ShowsARevocationMadeElsewhereAfterTheNextPoll", func(t *testing.T) {
		connection := f.connection(t, false)
		grant := f.grant(t, connection)
		m := f.client(t, connection)
		m, grants := m.wantRead(readGrants, connection.ConnectionID)
		m = settleReads(t, m, grants)
		if line := grantLine(m, grant); !strings.HasPrefix(line, "Grant live ") {
			t.Fatalf("setup: the grant is shown as %q", line)
		}
		if _, err := protocol.Call(context.Background(), f.socket, protocol.Request{Command: "revoke-connection-grant", GrantID: grant.GrantID}); err != nil {
			t.Fatal(err)
		}
		m, read := pollReads(t, m, m.poll()())
		m = settleReads(t, m, read)
		if line := grantLine(m, grant); !strings.HasPrefix(line, "Grant revoked ") {
			t.Fatalf("after the poll the grant revoked elsewhere is shown as %q", line)
		}
	})
}

type readFixture struct {
	dir, socket string
	// ready and reconnecting are active connections with a stored ready
	// health and a credential in custody; each case that uses one sets its
	// custody state first.
	ready, reconnecting store.Connection
}

// newReadFixture creates the client's space and the activated connections
// the read-order cases use, on the host in dir. It runs before anything
// else changes the host's database, since activating a connection opens
// it. Until a case sets their custody state they read unverified, so they
// never show a ready health beside the host's other connections.
func newReadFixture(t *testing.T, dir string) readFixture {
	t.Helper()
	f := readFixture{dir: dir, socket: filepath.Join(dir, "host.sock")}
	// A connection change sends a store update only to spaces that exist,
	// and the first message creates the client's space.
	if _, err := protocol.Call(context.Background(), f.socket, protocol.Request{Command: "send", Space: "work", RequestID: "create-space", Text: "Read the connections"}); err != nil {
		t.Fatal(err)
	}
	f.ready, f.reconnecting = f.connection(t, true), f.connection(t, true)
	f.setCustody(t, f.ready, auth.StateUnverified)
	f.setCustody(t, f.reconnecting, auth.StateUnverified)
	return f
}

// connection registers a Notion connection on its own account. With ready
// set, its credential custody holds a ready credential and its stored
// health reads ready.
func (f readFixture) connection(t *testing.T, ready bool) store.Connection {
	t.Helper()
	ctx := context.Background()
	account := fmt.Sprintf("acct-%d", time.Now().UnixNano())
	registered, err := protocol.Call(ctx, f.socket, protocol.Request{Command: "register-connection", ConnectionSpec: &store.ConnectionSpec{Provider: "notion", AccountID: account, AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: "https://mcp.example.test/mcp", SupportedActions: []string{"notion.read_page"}, EventCapabilities: []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	connection := *registered.Connection
	if !ready {
		return connection
	}
	seedD2Credential(t, f.dir, connection)
	database, err := store.Open(filepath.Join(f.dir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	err = database.ActivateConnectionForEpoch(ctx, connection.ConnectionID, connection.AccountEpoch, "oauth credential identity verified", time.Now().UnixMilli())
	if closeErr := database.Close(); err != nil || closeErr != nil {
		t.Fatalf("activate: %v %v", err, closeErr)
	}
	return connection
}

// setCustody makes credential custody hold the connection's credential in
// state, writing no store row, so no store update says anything changed.
func (f readFixture) setCustody(t *testing.T, connection store.Connection, state string) {
	t.Helper()
	ctx := context.Background()
	custody, err := auth.OpenFileCustody(filepath.Join(f.dir, "custody"))
	if err != nil {
		t.Fatal(err)
	}
	key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	record, err := custody.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = custody.PutState(ctx, key, record.Credential, state); err != nil {
		t.Fatal(err)
	}
}

func (f readFixture) grant(t *testing.T, connection store.Connection) store.ConnectionGrant {
	t.Helper()
	granted, err := protocol.Call(context.Background(), f.socket, protocol.Request{Command: "grant-connection", GrantSpec: &store.GrantSpec{ConnectionID: connection.ConnectionID, AccountEpoch: connection.AccountEpoch, ActionID: "notion.read_page", TargetScope: store.TargetScope{WorkspaceID: "ws-1", PageID: "page-1"}, GrantKind: "standing", GrantedBy: "owner", OriginatingAuthority: "test"}})
	if err != nil || granted.ConnectionGrant == nil {
		t.Fatalf("grant: %+v %v", granted, err)
	}
	return *granted.ConnectionGrant
}

// client is a client on the Connections surface, focused on connection,
// that has applied a fresh snapshot.
func (f readFixture) client(t *testing.T, connection store.Connection) model {
	t.Helper()
	m := d2Client(f.socket, "work", filepath.Join(f.dir, "outbox"))
	m.width = 200
	m.height = 400
	m.surface = "Connections"
	m.selectedConnectionID = connection.ConnectionID
	return refreshD2Client(t, m)
}

// failPoll delivers a poll of a socket nothing listens on.
func (f readFixture) failPoll(t *testing.T, m model) model {
	t.Helper()
	unreachable := m
	unreachable.socket = filepath.Join(f.dir, "missing.sock")
	polled, ok := unreachable.poll()().(pollResponse)
	if !ok || polled.err == nil {
		t.Fatalf("setup: the poll of a missing socket answered %+v", polled)
	}
	next, _ := m.Update(polled)
	return next.(model)
}

// pollTickCode identifies the poll tick, which waits a second when run.
var pollTickCode = reflect.ValueOf(nextPoll()).Pointer()

func isPollTick(cmd tea.Cmd) bool { return reflect.ValueOf(cmd).Pointer() == pollTickCode }

// pollReads delivers a poll's answer and returns the host requests the
// client sent in reply, without the poll tick, or nil if it sent none.
func pollReads(t *testing.T, m model, polled tea.Msg) (model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(polled)
	m = next.(model)
	if cmd == nil || isPollTick(cmd) {
		return m, nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var reads []tea.Cmd
		for _, each := range msg {
			if each != nil && !isPollTick(each) {
				reads = append(reads, each)
			}
		}
		return m, tea.Batch(reads...)
	default:
		return m, func() tea.Msg { return msg }
	}
}

// deliver delivers a host response, if there is one, and settles the
// requests the client sends in reply.
func deliver(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	if msg == nil {
		return m
	}
	next, follow := m.Update(msg)
	return settleReads(t, next.(model), follow)
}

// settleReads runs cmd and every host request the client sends in reply,
// delivering each response as Bubble Tea would. It never runs the poll tick.
func settleReads(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	queue, delivered := []tea.Cmd{cmd}, 0
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if next == nil || isPollTick(next) {
			continue
		}
		switch msg := next().(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case response:
			if delivered++; delivered > 64 {
				t.Fatal("the client kept sending host requests")
			}
			updated, follow := m.Update(msg)
			m = updated.(model)
			queue = append(queue, follow)
		}
	}
	return m
}

func selectedRow(t *testing.T, m model, connection store.Connection) string {
	t.Helper()
	for _, line := range strings.Split(m.View().Content, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "> "+connection.ConnectionID+" · ") {
			return line
		}
	}
	t.Fatalf("the focused connection's row is not shown:\n%s", m.View().Content)
	return ""
}

func custodyLine(m model) string {
	for _, line := range strings.Split(m.View().Content, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "Credential custody state ") {
			return line
		}
	}
	return ""
}

func grantLine(m model, grant store.ConnectionGrant) string {
	for _, line := range strings.Split(m.View().Content, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "Grant ") && strings.Contains(line, " · "+grant.GrantID+" · ") {
			return line
		}
	}
	return ""
}
