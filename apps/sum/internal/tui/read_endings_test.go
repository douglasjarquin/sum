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

// These tests follow the schedules of the second independent review of the
// ordered reads and the endings of a typed read, on the model alone, with
// readHost standing in for the host.

const custodyNotRead = "Credential custody state unknown (inspect connection)"

// Review 2 finding P2 1: an inspection that fails or whose answer is not
// applied leaves no custody state for its connection, so the earlier one is
// never shown as current again, whatever the client reads next.
func TestAFailedInspectionNeverLeavesItsEarlierCustodyShown(t *testing.T) {
	locked := &protocol.Rejection{Message: "database is locked"}
	// inspected is a client focused on cn_a that has inspected it while
	// custody held it ready.
	inspected := func(t *testing.T) (*readHost, model) {
		t.Helper()
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready"))
		h.custody["cn_a"], h.custody["cn_b"] = "ready", "ready"
		m := readsClientOn(t, h, "cn_a")
		m, _ = m.wantRead(readInspection, "cn_a")
		if m = h.serve(t, m); custodyLine(m) != "Credential custody state ready" {
			t.Fatalf("setup: the inspection shows %q", custodyLine(m))
		}
		return h, m
	}
	t.Run("Rejected", func(t *testing.T) {
		h, m := inspected(t)
		h.fail["inspect-connection"] = locked
		m, _ = m.wantRead(readInspection, "cn_a")
		if m = h.serve(t, m); custodyLine(m) != custodyNotRead {
			t.Fatalf("the failed inspection shows %q", custodyLine(m))
		}
	})
	t.Run("AnswerForANewerEpochIgnored", func(t *testing.T) {
		h, m := inspected(t)
		// The host replaces the account before the client reads the rows
		// again, so the next inspection describes an epoch it does not show.
		h.connections[0] = row("cn_a", "ae_2", "active", "ready")
		m, _ = m.wantRead(readInspection, "cn_a")
		if m = h.serve(t, m); custodyLine(m) != custodyNotRead {
			t.Fatalf("an ignored inspection leaves %q shown", custodyLine(m))
		}
	})
	t.Run("FailsAfterTheTargetChanged", func(t *testing.T) {
		h, m := inspected(t)
		m, _ = m.wantRead(readInspection, "cn_a")
		h.fail["inspect-connection"] = locked
		failed := h.answer(t, m)
		delete(h.fail, "inspect-connection")
		m, _ = m.wantRead(readInspection, "cn_b")
		m = h.serve(t, update(t, m, failed))
		m.selectedConnectionID = "cn_a"
		if custody := custodyLine(m); custody != custodyNotRead {
			t.Fatalf("an inspection that failed after the target changed leaves %q shown", custody)
		}
	})
}

// A read the operator typed shows as pending until it is answered, fails,
// or is dropped. A dropped read is never sent again on its own, and
// dropping it writes no notice.
func TestATypedReadIsPendingUntilAnsweredFailedOrDropped(t *testing.T) {
	t.Run("TargetRetiredByALaterList", func(t *testing.T) {
		now := time.Unix(1_800_000_000, 0)
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClient()
		m.clock = func() time.Time { return now }
		m.selectedConnectionID = "cn_a"
		m, _ = m.snapshot()
		m = h.serve(t, m)
		m, _ = m.wantRead(readGrants, "cn_a")
		held := h.answer(t, m)
		now = now.Add(idleRefreshInterval)
		m = update(t, m, emptyPoll())
		m, _ = typeCommand(t, m, "/connection-grants cn_absent")
		if !strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("setup: the typed read shows no pending read: %q", headerLine(m))
		}
		m = update(t, m, held)
		m.notice = "Keep this notice"
		m = h.serve(t, m)
		if strings.Contains(headerLine(m), "read pending") || m.notice != "Keep this notice" {
			t.Fatalf("the retired read: header %q notice %q", headerLine(m), m.notice)
		}
	})
	t.Run("DiscardedByAGrantChange", func(t *testing.T) {
		grant := store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		h.grants["cn_a"] = []store.ConnectionGrant{grant}
		m := readsClientOn(t, h, "cn_a")
		m, _ = typeCommand(t, m, "/connection-grants cn_a")
		held := h.answer(t, m)
		m = update(t, m, response{command: "grant-connection", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &grant}})
		if strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("the typed read the grant change discarded still shows as pending: %q", headerLine(m))
		}
		m = update(t, m, held)
		for range 8 {
			if !m.reads.inFlight {
				break
			}
			if m.reads.inFlightOrigin == readTyped || strings.Contains(headerLine(m), "read pending") {
				t.Fatalf("the discarded typed read was sent again as typed: %q (reads %+v)", headerLine(m), m.reads)
			}
			m = update(t, m, h.answer(t, m))
		}
		if !strings.HasSuffix(grantLine(m, grant), "revoked false") {
			t.Fatalf("the grant list was not read again after the change:\n%s", m.View().Content)
		}
	})
	for _, event := range []struct {
		name string
		msg  tea.Msg
	}{
		{"DiscardedByALostHost", pollResponse{err: errors.New("connection refused")}},
		{"DiscardedByAResynchronization", pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}}},
	} {
		t.Run(event.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			m := readsClientOn(t, h, "cn_a")
			m, _ = typeCommand(t, m, "/connections")
			held := h.answer(t, m)
			m = update(t, m, event.msg)
			if strings.Contains(headerLine(m), "read pending") {
				t.Fatalf("the discarded typed read still shows as pending: %q", headerLine(m))
			}
			m = update(t, m, held)
			for range 8 {
				if !m.reads.inFlight {
					break
				}
				if m.reads.inFlightKind == readList {
					t.Fatalf("the discarded typed read was sent again (reads %+v)", m.reads)
				}
				m = update(t, m, h.answer(t, m))
			}
		})
	}
}

// Review 2 finding P3: a read the operator asks for about another
// connection replaces a typed read's target without inheriting its typed
// origin, and only the new read is sent.
func TestAReplacedTargetDoesNotInheritATypedRead(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m, _ = m.snapshot()
	held := h.answer(t, m)
	m, _ = typeCommand(t, m, "/connection-grants cn_a")
	m.selectedConnectionID = "cn_b"
	m = update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if strings.Contains(headerLine(m), "read pending") {
		t.Fatalf("Enter on another connection inherited the typed read: %q", headerLine(m))
	}
	m = update(t, m, held)
	for range 8 {
		if !m.reads.inFlight {
			break
		}
		if m.reads.inFlightOrigin == readTyped || m.reads.inFlightConnection == "cn_a" {
			t.Fatalf("the replaced typed read was sent: %s %q origin %d", readCommands[m.reads.inFlightKind], m.reads.inFlightConnection, m.reads.inFlightOrigin)
		}
		if strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("a read nobody typed shows as pending: %q", headerLine(m))
		}
		m = update(t, m, h.answer(t, m))
	}
}

// Review 2 finding P2 2: a background read that cannot reach the host marks
// what it would have replaced but leaves the header connected, and the reads
// already wanted are still sent; neither failed read is asked for again by
// a poll inside the idle interval.
func TestABackgroundReadThatCannotReachTheHostLeavesTheHeaderConnected(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	grant := store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.custody["cn_a"] = "ready"
	h.grants["cn_a"] = []store.ConnectionGrant{grant}
	m := readsClient()
	m.clock = func() time.Time { return now }
	m.selectedConnectionID = "cn_a"
	m, _ = m.snapshot()
	m = h.serve(t, m)
	m = h.serve(t, update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}))
	now = now.Add(idleRefreshInterval)
	m = update(t, m, emptyPoll())
	m = update(t, m, h.answer(t, m))
	if !m.reads.inFlight || m.reads.inFlightKind != readInspection || m.reads.inFlightOrigin != readBackground {
		t.Fatalf("setup: the idle list did not send the background inspection (reads %+v)", m.reads)
	}
	refused := errors.New("connection refused")
	h.fail["inspect-connection"], h.fail["list-connection-grants"] = refused, refused
	m = update(t, m, h.answer(t, m))
	if !m.reads.inFlight || m.reads.inFlightKind != readGrants {
		t.Fatalf("the wanted grant read was not sent after the unreachable inspection (reads %+v)", m.reads)
	}
	m = update(t, m, h.answer(t, m))
	header := headerLine(m)
	if !m.connected || !strings.HasSuffix(header, " · connected") {
		t.Fatalf("a background read that could not reach the host changed the connected header: %q", header)
	}
	if custody := custodyLine(m); custody != custodyNotRead || grantLine(m, grant) != "" || !strings.Contains(m.View().Content, "Grants unknown") {
		t.Fatalf("the unreachable background reads are not marked: custody %q\n%s", custody, m.View().Content)
	}
	if m = update(t, m, emptyPoll()); m.reads.inFlight {
		t.Fatalf("a poll inside the interval asked for a failed read again (reads %+v)", m.reads)
	}
}
