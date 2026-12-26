package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests check the connection-state read rules in reads.go on the
// model alone: no host answers them, so each answer is a value the test
// hands the client as the answer to the read it has in flight.

// answerRead hands m a response the host never sent, as the answer to a
// read of the same kind that m sends now, and returns what Update returns.
// The client applies only the answer to the read it has in flight.
func answerRead(t *testing.T, m model, msg response) (tea.Model, tea.Cmd) {
	t.Helper()
	kind, ok := connectionRead(msg.command)
	if !ok {
		t.Fatalf("%s is not a connection-state read", msg.command)
	}
	m, _ = m.wantRead(kind, msg.connectionID)
	if !m.reads.inFlight || m.reads.inFlightKind != kind {
		t.Fatalf("setup: the client sent no %s (reads %+v)", msg.command, m.reads)
	}
	msg.readToken = m.reads.token
	return m.Update(msg)
}

// answer delivers msg as the answer to the read m has in flight, which
// must be msg's kind and connection.
func answer(t *testing.T, m model, msg response) model {
	t.Helper()
	kind, _ := connectionRead(msg.command)
	if !m.reads.inFlight || m.reads.inFlightKind != kind || m.reads.inFlightConnection != msg.connectionID {
		t.Fatalf("the read in flight is %s %q, not %s %q (reads %+v)", readCommands[m.reads.inFlightKind], m.reads.inFlightConnection, msg.command, msg.connectionID, m.reads)
	}
	msg.readToken = m.reads.token
	next, _ := m.Update(msg)
	return next.(model)
}

func readsClient() model {
	m := d2Client("", "work", "")
	m.width, m.height = 200, 100
	m.surface = "Connections"
	m.bodyFocus = true
	return m
}

func row(id, epoch, status, health string) store.Connection {
	return store.Connection{ConnectionID: id, Provider: "notion", Status: status, HealthState: health, AccountLabel: "Research", AccountEpoch: epoch}
}

func snapshotAnswer(sequence int64, connections ...store.Connection) response {
	return response{command: "snapshot", value: protocol.Response{Snapshot: &store.Snapshot{Sequence: sequence, Connections: connections}}}
}

func inspectionAnswer(connection store.Connection, custody string) response {
	return response{command: "inspect-connection", connectionID: connection.ConnectionID, value: protocol.Response{Connection: &connection, CredentialState: custody}}
}

func grantsAnswer(id string, grants ...store.ConnectionGrant) response {
	return response{command: "list-connection-grants", connectionID: id, value: protocol.Response{ConnectionGrants: grants}}
}

func emptyPoll() pollResponse { return pollResponse{updates: &store.Updates{Items: []store.Update{}}} }

func update(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	next, _ := m.Update(msg)
	return next.(model)
}

// Rule 1: while a read is in flight, no sender sends another; each records
// what it wants, and the answer sends exactly one next read.
func TestEveryConnectionReadSenderWaitsForTheReadInFlight(t *testing.T) {
	a := row("cn_a", "ae_1", "active", "ready")
	for _, sender := range []struct {
		name string
		want readKind
		send func(model) model
	}{
		{"Init", readSnapshot, func(m model) model { return update(t, m, initialSnapshot{}) }},
		{"Ctrl+R", readList, func(m model) model { return update(t, m, ctrlKey('r')) }},
		{"palette refresh", readList, func(m model) model {
			for _, action := range m.paletteActions() {
				if action.id == "refresh" {
					m, _ = action.run(m)
				}
			}
			return m
		}},
		{"opening Connections", readList, func(m model) model { m, _ = m.gotoSurface("Connections"); return m }},
		{"Enter on a connection", readInspection, func(m model) model { return update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}) }},
		{"/connections", readList, func(m model) model { m.input.SetValue("/connections"); m, _ = m.submitComposer(); return m }},
		{"/connection-grants", readGrants, func(m model) model {
			m.input.SetValue("/connection-grants cn_a")
			m, _ = m.submitComposer()
			return m
		}},
		{"a poll that reports an update", readSnapshot, func(m model) model {
			return update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: 2, Kind: "connections"}}}})
		}},
		{"a poll that asks to resynchronize", readSnapshot, func(m model) model {
			return update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}})
		}},
		{"a mutation's answer", readSnapshot, func(m model) model {
			return update(t, m, response{command: "pause-connection", mutation: true, interactive: true, value: protocol.Response{Connection: &a}})
		}},
		{"a stale task revision", readSnapshot, func(m model) model {
			return update(t, m, response{command: "queue-task", mutation: true, err: &protocol.Rejection{Message: "stale", Kind: "stale_task_revision"}})
		}},
	} {
		t.Run(sender.name, func(t *testing.T) {
			m := readsClient()
			m.selectedConnectionID = "cn_a"
			next, _ := answerRead(t, m, snapshotAnswer(1, a))
			m = next.(model)
			m, _ = m.snapshot()
			token := m.reads.token
			m.reads.wanted = [readKinds]bool{}
			m = sender.send(m)
			if m.reads.token != token {
				t.Fatalf("%s sent a read while one was in flight", sender.name)
			}
			if !m.reads.wanted[sender.want] {
				t.Fatalf("%s did not ask for a %s (reads %+v)", sender.name, readCommands[sender.want], m.reads)
			}
			next, _ = m.Update(response{command: "snapshot", readToken: token, value: protocol.Response{Snapshot: &store.Snapshot{Sequence: 1, Connections: []store.Connection{a}}}})
			m = next.(model)
			if m.reads.token != token+1 || !m.reads.inFlight {
				t.Fatalf("the answer sent %d reads, want one (reads %+v)", m.reads.token-token, m.reads)
			}
		})
	}
}

// Rule 1: only the answer to the read in flight is applied, and any other
// answer leaves the slot held.
func TestTheClientAppliesOnlyTheAnswerToTheReadInFlight(t *testing.T) {
	m := readsClient()
	m, _ = m.snapshot()
	token := m.reads.token
	for _, stray := range []uint64{0, token - 1, token + 1} {
		msg := snapshotAnswer(5, row("cn_stray", "ae_1", "active", "ready"))
		msg.readToken = stray
		m = update(t, m, msg)
		if len(m.connections) != 0 || !m.reads.inFlight {
			t.Fatalf("an answer with token %d was applied or freed the slot (reads %+v)", stray, m.reads)
		}
	}
	m = answer(t, m, snapshotAnswer(5, row("cn_a", "ae_1", "active", "ready")))
	if len(m.connections) != 1 || m.reads.inFlight {
		t.Fatalf("the answer to the read in flight was not applied (reads %+v)", m.reads)
	}
}

// Rule 2: an answer to a read sent before the client lost the host,
// reconnected, or was told to resynchronize is discarded and frees the slot.
// Its rows are not applied and stay marked failed. The poll that reconnects
// or resynchronizes asks for a snapshot; after a loss alone, the discarded
// answer reached the host, so the next poll asks for none, as on main, and
// reads the rows again.
func TestAnAnswerToAReadSentBeforeTheHostChangedIsDiscarded(t *testing.T) {
	disconnected := errors.New("connection refused")
	for _, event := range []struct {
		name string
		msgs []tea.Msg
		next readKind
	}{
		{"a failed poll", []tea.Msg{pollResponse{err: disconnected}}, readList},
		{"a failed request", []tea.Msg{response{command: "pause-connection", mutation: true, err: disconnected}}, readList},
		{"a reconnection", []tea.Msg{pollResponse{err: disconnected}, emptyPoll()}, readSnapshot},
		{"a resynchronization", []tea.Msg{pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}}}, readSnapshot},
	} {
		t.Run(event.name, func(t *testing.T) {
			m := readsClient()
			next, _ := answerRead(t, m, snapshotAnswer(1, row("cn_a", "ae_1", "active", "unverified")))
			m = next.(model)
			m, _ = m.snapshot()
			for _, msg := range event.msgs {
				m = update(t, m, msg)
			}
			m = answer(t, m, snapshotAnswer(1, row("cn_a", "ae_1", "active", "ready")))
			if m.connections[0].HealthState != "unverified" || !m.reads.rowsFailed {
				t.Fatalf("after %s the earlier answer's rows were applied: %+v (reads %+v)", event.name, m.connections[0], m.reads)
			}
			if !m.reads.inFlight {
				m = update(t, m, emptyPoll())
			}
			if !m.reads.inFlight || m.reads.inFlightKind != event.next {
				t.Fatalf("after %s the next read is not a %s (reads %+v)", event.name, readCommands[event.next], m.reads)
			}
		})
	}
}

// Rule 3: the operator's inspection and grant-list targets outlive a
// discarded answer, are read again after the snapshot that follows, and
// are forgotten when a snapshot no longer has the connection.
func TestTheOperatorsReadTargetsAreReadAgainAfterEverySnapshot(t *testing.T) {
	a := row("cn_a", "ae_1", "active", "ready")
	m := readsClient()
	m.selectedConnectionID = "cn_a"
	next, _ := answerRead(t, m, snapshotAnswer(1, a))
	m = update(t, next.(model), tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.reads.inFlight || m.reads.inFlightKind != readInspection || !m.reads.wanted[readGrants] {
		t.Fatalf("Enter did not inspect the connection and ask for its grants (reads %+v)", m.reads)
	}
	// The grant list, not yet sent, is dropped with the host as failed.
	m = update(t, m, pollResponse{err: errors.New("connection refused")})
	if m.reads.wanted[readGrants] || !m.reads.grantsFailed {
		t.Fatalf("the grant list asked for before the loss was kept (reads %+v)", m.reads)
	}
	m = answer(t, m, inspectionAnswer(a, "ready"))
	if m.credentialStates["cn_a"] != "" {
		t.Fatal("the inspection sent before the host was lost was applied")
	}
	if m.reads.inFlight {
		t.Fatalf("a read was sent while the host is lost and nothing asked for it (reads %+v)", m.reads)
	}
	// The discarded inspection reached the host, so, as on main, the poll
	// that finds it takes no snapshot; the next snapshot reads the targets.
	if m = update(t, m, emptyPoll()); m.reads.inFlight {
		t.Fatalf("the poll after an answer that reached the host sent a read (reads %+v)", m.reads)
	}
	m, _ = m.snapshot()
	m = answer(t, m, snapshotAnswer(1, a))
	m = answer(t, m, inspectionAnswer(a, "ready"))
	m = answer(t, m, grantsAnswer("cn_a", store.ConnectionGrant{GrantID: "cg_1", ConnectionID: "cn_a", AccountEpoch: "ae_1"}))
	if m.credentialStates["cn_a"] != "ready" || len(m.shownGrants(a)) != 1 || m.reads.inFlight {
		t.Fatalf("after the reconnection the targets were not read again: custody %q grants %+v reads %+v", m.credentialStates["cn_a"], m.connectionGrants, m.reads)
	}
	m, _ = m.snapshot()
	m = answer(t, m, snapshotAnswer(2))
	if m.reads.inspectTarget != "" || m.reads.grantTarget != "" || m.reads.inFlight || len(m.connectionGrants) != 0 {
		t.Fatalf("the targets of a connection that is gone were kept (reads %+v)", m.reads)
	}
}

// Rule 4: a grant list belongs to the grant-list target. An answer for
// another connection is not applied, and the list is shown only on its
// connection's row, at the account epoch shown.
func TestAGrantListIsShownOnlyOnItsConnectionAtTheShownEpoch(t *testing.T) {
	a, b := row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready")
	m := readsClient()
	next, _ := answerRead(t, m, snapshotAnswer(1, a, b))
	m = next.(model)
	m, _ = m.wantRead(readGrants, "cn_a")
	m = answer(t, m, grantsAnswer("cn_a", store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}))
	m, _ = m.wantRead(readGrants, "cn_a")
	m, _ = m.wantRead(readGrants, "cn_b")
	if len(m.connectionGrants) != 0 {
		t.Fatal("moving the grant-list target kept the previous connection's list")
	}
	m = answer(t, m, grantsAnswer("cn_a", store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}))
	if len(m.connectionGrants) != 0 {
		t.Fatal("a grant list for a connection that is no longer the target was applied")
	}
	m = answer(t, m, grantsAnswer("cn_b", store.ConnectionGrant{GrantID: "cg_old", ConnectionID: "cn_b", AccountEpoch: "ae_0", RevokedAt: 1}, store.ConnectionGrant{GrantID: "cg_b", ConnectionID: "cn_b", AccountEpoch: "ae_1"}))
	for _, focus := range []struct {
		id     string
		want   []string
		forbid []string
	}{
		{"cn_b", []string{"Grant live · cg_b · "}, []string{"cg_old", "cg_a"}},
		{"cn_a", nil, []string{"cg_b", "cg_old", "cg_a"}},
	} {
		m.selectedConnectionID = focus.id
		surface := m.View().Content
		for _, want := range focus.want {
			if !strings.Contains(surface, want) {
				t.Fatalf("focused on %s the surface lacks %q:\n%s", focus.id, want, surface)
			}
		}
		for _, forbid := range focus.forbid {
			if strings.Contains(surface, forbid) {
				t.Fatalf("focused on %s the surface shows %q:\n%s", focus.id, forbid, surface)
			}
		}
	}
}

// Rule 5: a grant or revocation the client makes discards the grant list
// of that connection in flight, shows the grant it returned, and reads the
// list again.
func TestAGrantChangeTheClientMadeIsNeverUndoneByAnEarlierList(t *testing.T) {
	a := row("cn_a", "ae_1", "active", "ready")
	unrevoked := store.ConnectionGrant{GrantID: "cg_1", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	revoked := unrevoked
	revoked.RevokedAt = 7
	added := store.ConnectionGrant{GrantID: "cg_2", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	m := readsClient()
	m.selectedConnectionID = "cn_a"
	next, _ := answerRead(t, m, snapshotAnswer(1, a))
	m = next.(model)
	m, _ = m.wantRead(readGrants, "cn_a")
	m = answer(t, m, grantsAnswer("cn_a", unrevoked))
	m, _ = m.wantRead(readGrants, "cn_a")
	m = update(t, m, response{command: "revoke-connection-grant", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &revoked}})
	m = update(t, m, response{command: "grant-connection", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &added}})
	if lines := m.shownGrants(a); len(lines) != 2 || lines[0].RevokedAt == 0 || lines[1].GrantID != "cg_2" {
		t.Fatalf("the grants the changes returned are not shown: %+v", lines)
	}
	m = answer(t, m, grantsAnswer("cn_a", unrevoked))
	if lines := m.shownGrants(a); len(lines) != 2 || lines[0].RevokedAt == 0 {
		t.Fatalf("a grant list read before the revocation was applied after it: %+v", lines)
	}
	if !m.reads.wanted[readGrants] && !(m.reads.inFlight && m.reads.inFlightKind == readGrants) {
		t.Fatalf("the grant list was not asked for again (reads %+v)", m.reads)
	}
}

// Rule 6: after a failed snapshot or list the rows are not asked for again
// until the next poll, which asks for the list, and once a list is applied
// the polls after it ask for none.
func TestAFailedRowReadIsAskedForAgainAtTheNextPollOnly(t *testing.T) {
	for _, kind := range []readKind{readSnapshot, readList} {
		for _, failure := range []error{&protocol.Rejection{Message: "database is locked"}, errors.New("connection refused")} {
			m := readsClient()
			m, _ = m.wantRead(kind, "")
			token := m.reads.token
			m = answer(t, m, response{command: readCommands[kind], err: failure})
			if m.reads.token != token || !m.reads.rowsFailed {
				t.Fatalf("after a %s failed with %v the client sent %d reads, rows failed %t", readCommands[kind], failure, m.reads.token-token, m.reads.rowsFailed)
			}
			if failure.Error() == "connection refused" {
				m = update(t, m, emptyPoll())
				m = answer(t, m, snapshotAnswer(1))
				continue
			}
			m = update(t, m, emptyPoll())
			if !m.reads.inFlight || m.reads.inFlightKind != readList {
				t.Fatalf("after a %s failed with %v the next poll asked for no list (reads %+v)", readCommands[kind], failure, m.reads)
			}
			m = answer(t, m, response{command: "list-connections", value: protocol.Response{Connections: []store.Connection{}}})
			if m = update(t, m, emptyPoll()); m.reads.inFlight || m.reads.rowsFailed {
				t.Fatalf("after an applied list the poll asked for another read (reads %+v)", m.reads)
			}
		}
	}
}

// Rule 7: an idle, connected client reads the list again once the interval
// has passed since the last applied snapshot was sent, and the operator's
// targets with it.
func TestAnIdleClientReadsAgainAfterTheInterval(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	a := row("cn_a", "ae_1", "active", "ready")
	m := readsClient()
	m.clock = func() time.Time { return now }
	m.selectedConnectionID = "cn_a"
	m, _ = m.snapshot()
	sent := now
	now = now.Add(5 * time.Second)
	m = answer(t, m, snapshotAnswer(1, a))
	m = update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	m = answer(t, m, inspectionAnswer(a, "ready"))
	m = answer(t, m, grantsAnswer("cn_a"))
	now = sent.Add(idleRefreshInterval - time.Millisecond)
	if m = update(t, m, emptyPoll()); m.reads.inFlight {
		t.Fatalf("a poll before the interval asked for a snapshot (reads %+v)", m.reads)
	}
	now = sent.Add(idleRefreshInterval)
	m = update(t, m, emptyPoll())
	m = answer(t, m, response{command: "list-connections", value: protocol.Response{Connections: []store.Connection{row("cn_a", "ae_1", "active", "expired")}}})
	if !strings.Contains(m.View().Content, "health expired") {
		t.Fatalf("the idle list was not applied:\n%s", m.View().Content)
	}
	m = answer(t, m, inspectionAnswer(row("cn_a", "ae_1", "active", "expired"), "expired"))
	m = answer(t, m, grantsAnswer("cn_a"))
	if m.reads.inFlight || m.reads.lastRows != now {
		t.Fatalf("the idle refresh did not settle (reads %+v)", m.reads)
	}
}

// Rule 8: a read that keeps being asked for never starves another, every
// kind of answer frees the slot, and a mutation is sent while a read is in
// flight.
func TestReadsTakeTurnsAndNeverBlockAMutation(t *testing.T) {
	a := row("cn_a", "ae_1", "active", "ready")
	m := readsClient()
	m.selectedConnectionID = "cn_a"
	next, _ := answerRead(t, m, snapshotAnswer(1, a))
	m = next.(model)
	m, _ = m.snapshot()
	m, _ = m.wantRead(readInspection, "cn_a")
	sent := map[readKind]bool{}
	for range 3 {
		m, _ = m.snapshot()
		kind := m.reads.inFlightKind
		sent[kind] = true
		switch kind {
		case readSnapshot:
			m = answer(t, m, snapshotAnswer(1, a))
		case readInspection:
			m = answer(t, m, inspectionAnswer(a, "ready"))
		}
	}
	if !sent[readInspection] {
		t.Fatal("a snapshot asked for after every answer starved the inspection")
	}

	for _, failure := range []response{
		{command: "inspect-connection", connectionID: "cn_a", err: &protocol.Rejection{Message: "connection not found"}},
		{command: "inspect-connection", connectionID: "cn_a", err: errors.New("connection refused")},
		{command: "inspect-connection", connectionID: "cn_a", err: errors.New("context deadline exceeded")},
	} {
		m := readsClient()
		m, _ = m.wantRead(readInspection, "cn_a")
		if m = answer(t, m, failure); m.reads.inFlight {
			t.Fatalf("%v did not free the slot (reads %+v)", failure.err, m.reads)
		}
		if m, _ = m.snapshot(); !m.reads.inFlight {
			t.Fatalf("after %v the next read was not sent", failure.err)
		}
	}

	m, _ = m.snapshot()
	m.input.SetValue("/connection-pause cn_a")
	m, cmd := m.submitComposer()
	if cmd == nil || !m.busy || m.busyCommand != "pause-connection" {
		t.Fatalf("a mutation waited for the read in flight: busy %t %q", m.busy, m.busyCommand)
	}
}

// The custody line says a read is on its way instead of asking the
// operator to inspect a connection already being inspected again.
func TestTheCustodyLineSaysWhenItIsBeingRead(t *testing.T) {
	a := row("cn_a", "ae_1", "active", "ready")
	m := readsClient()
	m.selectedConnectionID = "cn_a"
	next, _ := answerRead(t, m, snapshotAnswer(1, a))
	m = next.(model)
	if !strings.Contains(m.View().Content, "Credential custody state unknown (inspect connection)") {
		t.Fatalf("an uninspected connection does not ask to be inspected:\n%s", m.View().Content)
	}
	m, _ = m.wantRead(readInspection, "cn_a")
	if !strings.Contains(m.View().Content, "Credential custody state unknown (reading)") {
		t.Fatalf("an inspection in flight is not shown:\n%s", m.View().Content)
	}
	m = answer(t, m, inspectionAnswer(a, "ready"))
	if !strings.Contains(m.View().Content, "Credential custody state ready") {
		t.Fatalf("the inspection was not shown:\n%s", m.View().Content)
	}
}
