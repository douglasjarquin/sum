package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the third independent review of the
// ordered reads, on the model alone, with readHost standing in for the host.

// fullID is a connection ID as long as the ones the store makes.
const fullID = "cn_0193a5b2-7c4d-7e8f-9a0b-1c2d3e4f5a6b"

// lostAck delivers a pause whose acknowledgement never arrived.
func lostAck(t *testing.T, m model, id string) model {
	t.Helper()
	m, cmd := typeCommand(t, m, "/connection-pause "+id)
	if cmd == nil || !m.busy {
		t.Fatalf("setup: the pause was not sent while a read was pending")
	}
	return update(t, m, response{command: "pause-connection", connectionID: id, mutation: true, interactive: true, err: errors.New("connection refused")})
}

// Review 3 finding P2 1: rows a list failed to replace are marked as last
// read on the Thread summary and on Connections, however many polls
// succeed, until a list is applied.
func TestStaleRowsAreMarkedWhereverHealthIsShown(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClient()
	m.clock = func() time.Time { return now }
	m.selectedConnectionID = "cn_a"
	m, _ = m.snapshot()
	m = h.serve(t, m)
	h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
	h.fail["list-connections"] = &protocol.Rejection{Message: "database is locked"}
	surfaces := func(m model) map[string]string {
		shown := map[string]string{}
		for _, surface := range []string{"Thread", "Connections"} {
			m.surface = surface
			shown[surface] = m.View().Content
		}
		return shown
	}
	now = now.Add(idleRefreshInterval)
	for round := range 3 {
		m = h.serve(t, update(t, m, emptyPoll()))
		for surface, content := range surfaces(m) {
			if !strings.Contains(content, staleRows) || !strings.Contains(content, "health ready") {
				t.Fatalf("rejection %d: %s does not mark the rows as last read:\n%s", round+1, surface, content)
			}
		}
	}
	delete(h.fail, "list-connections")
	m = h.serve(t, update(t, m, emptyPoll()))
	for surface, content := range surfaces(m) {
		if strings.Contains(content, staleRows) || !strings.Contains(content, "health expired") {
			t.Fatalf("after an applied list %s is not shown as current:\n%s", surface, content)
		}
	}
}

// Review 3 finding P2 2's schedule, now as on main. A typed grant list sent
// before the loss is answered after the reconnection asked for the recovery
// snapshot, which waited behind it. Main sent that snapshot at once, so the
// grant list's answer, here a rejection, came after the snapshot's there:
// its notice is the one shown, and the snapshot still resolves the lost
// acknowledgement.
func TestARecoverySnapshotThatWaitedKeepsTheNoticeOfTheAnswerBeforeIt(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m, _ = typeCommand(t, m, "/connection-grants cn_absent")
	held := h.answer(t, m)
	held.err = &protocol.Rejection{Message: "connection not found"}
	m = lostAck(t, m, "cn_a")
	m = update(t, m, emptyPoll())
	if m.reads.inFlightKind != readGrants || !m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the recovery snapshot is not waiting behind the grant list (reads %+v)", m.reads)
	}
	m = h.serve(t, update(t, m, held))
	if m.detachedMutation != "" || strings.Contains(headerLine(m), "acknowledgment unknown") {
		t.Fatalf("the recovery snapshot did not resolve the lost acknowledgement: detached %q header %q", m.detachedMutation, headerLine(m))
	}
	if want := held.err.Error(); m.notice != want || !strings.Contains(m.View().Content, want) {
		t.Fatalf("the notice is %q, not the grant list's rejection %q", m.notice, want)
	}
}

// Review 3 finding P2 3, now as on main: after the host is lost, a read
// discarded with the host is not sent again, and any answer that reaches the
// host before the poll that finds it, a connection read's included, shows
// the host connected, so that poll takes no recovery snapshot and
// `mutation acknowledgment unknown` stays until a snapshot is applied. A
// background read, which main never sends, says nothing about the host.
func TestEveryAnswerButABackgroundReadsSaysWhetherTheHostIsReached(t *testing.T) {
	t.Parallel()
	resolved := func(t *testing.T, m model) {
		t.Helper()
		if m.detachedMutation != "" || !strings.Contains(m.notice, "authoritative host projection resynchronized") {
			t.Fatalf("the snapshot did not resolve the lost acknowledgement: detached %q notice %q", m.detachedMutation, m.notice)
		}
		if header := headerLine(m); !strings.Contains(header, " · connected") {
			t.Fatalf("the applied snapshot left the header %q", header)
		}
	}
	// noRecovery checks that the client shows the host connected with the
	// rows marked failed, and that three polls with no update take no
	// snapshot and read the rows again.
	noRecovery := func(t *testing.T, h *readHost, m model) model {
		t.Helper()
		if header := headerLine(m); !strings.Contains(header, " · connected") || !m.reads.rowsFailed {
			t.Fatalf("the answer after the loss: header %q rows failed %t", header, m.reads.rowsFailed)
		}
		for range 3 {
			m = quietPoll(t, h, m)
		}
		if m.reads.rowsFailed || m.connections[0].HealthState != "expired" {
			t.Fatalf("the quiet polls did not read the rows again: rows failed %t connections %+v", m.reads.rowsFailed, m.connections)
		}
		return m
	}
	t.Run("TypedListHeldAcrossTheLoss", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m, _ = typeCommand(t, m, "/connections")
		held := h.answer(t, m)
		m = lostAck(t, m, "cn_a")
		h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
		if m = update(t, m, held); m.reads.inFlight || strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("the typed read discarded with the host was sent again or still pending: header %q (reads %+v)", headerLine(m), m.reads)
		}
		if m.connections[0].HealthState != "ready" {
			t.Fatalf("the discarded list was applied: %+v", m.connections)
		}
		m = noRecovery(t, h, m)
		if m.detachedMutation == "" {
			t.Fatal("a list resolved the lost acknowledgement")
		}
		// On Connections the refresh also reads the list, whose answer then
		// clears the notice, as on main.
		if m = h.serve(t, update(t, m, ctrlKey('r'))); m.detachedMutation != "" || strings.Contains(headerLine(m), "acknowledgment unknown") {
			t.Fatalf("the refresh did not resolve the lost acknowledgement: detached %q header %q", m.detachedMutation, headerLine(m))
		}
	})
	t.Run("TypedListHeldAcrossAFailedPoll", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m, _ = typeCommand(t, m, "/connections")
		held := h.answer(t, m)
		m = update(t, m, pollResponse{err: errors.New("connection refused")})
		h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
		noRecovery(t, h, update(t, m, held))
	})
	// Main sent the typed list when it was asked for, before the loss, so
	// its answer says nothing about the host after it: the list, still
	// waiting for the slot, is dropped with the host as failed, and the poll
	// that finds the host takes the recovery snapshot.
	t.Run("ListAskedForBeforeTheLoss", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m, _ = m.wantRead(readInspection, "cn_a")
		held := h.answer(t, m)
		held.err = errors.New("context deadline exceeded")
		m, _ = typeCommand(t, m, "/connections")
		if !m.reads.wanted[readList] || !strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("setup: the typed list is not waiting (reads %+v)", m.reads)
		}
		m = lostAck(t, m, "cn_a")
		if m.reads.wanted[readList] || strings.Contains(headerLine(m), "read pending") || !m.reads.rowsFailed {
			t.Fatalf("the typed list asked for before the loss was kept: header %q (reads %+v)", headerLine(m), m.reads)
		}
		// The discarded inspection could not reach the host either.
		if m = update(t, m, held); !strings.Contains(headerLine(m), "OFFLINE") || m.reads.inFlight {
			t.Fatalf("a read was sent after the discarded inspection: header %q (reads %+v)", headerLine(m), m.reads)
		}
		h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
		if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
			t.Fatalf("the reconnection asked for no recovery snapshot (reads %+v)", m.reads)
		}
		m = h.serve(t, m)
		resolved(t, m)
		if m.connections[0].HealthState != "expired" || m.reads.rowsFailed {
			t.Fatalf("the recovery snapshot did not replace the rows: %+v (reads %+v)", m.connections, m.reads)
		}
	})
	t.Run("BackgroundListHeldAcrossALoss", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		h.fail["list-connections"] = &protocol.Rejection{Message: "database is locked"}
		m, _ = typeCommand(t, m, "/connections")
		m = h.serve(t, m)
		delete(h.fail, "list-connections")
		if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readList || m.reads.inFlightOrigin != readBackground {
			t.Fatalf("setup: the poll did not read the failed rows in the background (reads %+v)", m.reads)
		}
		held := h.answer(t, m)
		m = update(t, m, pollResponse{err: errors.New("connection refused")})
		if m = update(t, m, held); !strings.Contains(headerLine(m), "OFFLINE") {
			t.Fatalf("a background answer after the loss showed the host reached: %q", headerLine(m))
		}
		if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
			t.Fatalf("the reconnection asked for no snapshot (reads %+v)", m.reads)
		}
		if m = h.serve(t, m); m.reads.rowsFailed || !strings.Contains(headerLine(m), " · connected") {
			t.Fatalf("the recovery snapshot did not apply: header %q (reads %+v)", headerLine(m), m.reads)
		}
	})
	// A snapshot discarded with the host is applied apart from its rows, as
	// main applies it, so the poll cursor and the projection are main's and
	// the next polls take no snapshot.
	t.Run("SnapshotHeldAcrossALoss", func(t *testing.T) {
		for _, loss := range []string{"poll", "acknowledgement"} {
			t.Run(loss, func(t *testing.T) {
				h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
				h.results = []store.Result{{ID: 1, Kind: "summary", Content: "a summary"}}
				m := readsClientOn(t, h, "cn_a")
				h.sequence, h.results = 2, append(h.results, store.Result{ID: 2, Kind: "note", Content: "a note"})
				h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
				if m = update(t, m, h.poll(m)); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
					t.Fatalf("setup: the update asked for no snapshot (reads %+v)", m.reads)
				}
				held := h.answer(t, m)
				if loss == "poll" {
					m = update(t, m, pollResponse{err: errors.New("connection refused")})
				} else {
					m = lostAck(t, m, "cn_a")
				}
				m = update(t, m, held)
				if m.sequence != 2 || len(m.results) != 2 || m.connections[0].HealthState != "ready" || !m.reads.rowsFailed || !strings.Contains(headerLine(m), " · connected") {
					t.Fatalf("the discarded snapshot: sequence %d results %+v connections %+v rows failed %t header %q", m.sequence, m.results, m.connections, m.reads.rowsFailed, headerLine(m))
				}
				if loss == "acknowledgement" {
					resolved(t, m)
				}
				for range 2 {
					if m = quietPoll(t, h, update(t, m, h.poll(m))); m.connections[0].HealthState != "expired" {
						t.Fatalf("the polls after the discarded snapshot did not read the rows: %+v", m.connections)
					}
				}
			})
		}
	})
	// A read discarded at the reconnection that cannot reach the host loses
	// it again, as on main. The recovery snapshot waiting behind it was
	// asked for before that loss, so it is dropped as failed, and the next
	// poll takes another, which shows the host reached when it is answered.
	t.Run("DiscardedReadThatCannotReachTheHost", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m, _ = typeCommand(t, m, "/connections")
		held := h.answer(t, m)
		held.err = errors.New("context deadline exceeded")
		m = update(t, m, pollResponse{err: errors.New("connection refused")})
		if m = update(t, m, emptyPoll()); !strings.Contains(headerLine(m), " · connected") {
			t.Fatalf("setup: the reconnection left the header %q", headerLine(m))
		}
		if !m.reads.wanted[readSnapshot] {
			t.Fatalf("setup: the recovery snapshot is not waiting behind the discarded list (reads %+v)", m.reads)
		}
		if m = update(t, m, held); !strings.Contains(headerLine(m), "OFFLINE") || m.reads.inFlight || m.reads.wanted[readSnapshot] || !m.reads.rowsFailed {
			t.Fatalf("a discarded read that could not reach the host: header %q (reads %+v)", headerLine(m), m.reads)
		}
		if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
			t.Fatalf("the next poll asked for no recovery snapshot (reads %+v)", m.reads)
		}
		if m = h.serve(t, m); !strings.Contains(headerLine(m), " · connected") || m.reads.rowsFailed {
			t.Fatalf("the recovery snapshot: header %q (reads %+v)", headerLine(m), m.reads)
		}
	})
	// As on main, a rejected recovery snapshot is not asked for again by a
	// poll with no update, and a list never resolves the acknowledgement;
	// the operator's refresh does. On Connections the refresh also reads
	// the list, whose answer then clears the notice, as on main.
	t.Run("ListAnsweredAfterARejectedRecoverySnapshot", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
		delete(h.fail, "snapshot")
		m, _ = typeCommand(t, m, "/connections")
		if m = h.serve(t, m); m.detachedMutation == "" {
			t.Fatalf("a list resolved the lost acknowledgement: detached %q", m.detachedMutation)
		}
		if m = quietPoll(t, h, m); m.detachedMutation == "" {
			t.Fatalf("a poll with no update resolved the lost acknowledgement: detached %q", m.detachedMutation)
		}
		if m = h.serve(t, update(t, m, ctrlKey('r'))); m.detachedMutation != "" || strings.Contains(headerLine(m), "acknowledgment unknown") || !strings.Contains(headerLine(m), " · connected") {
			t.Fatalf("the refresh did not resolve the lost acknowledgement: detached %q header %q", m.detachedMutation, headerLine(m))
		}
	})
}

// Review 3 finding P2 4: at 80 columns, with connection IDs as long as the
// store makes them, the header shows a typed read as pending beside every
// other indicator. Replacing that read with Enter on another connection
// writes no notice, and it no longer shows as pending even while it is in
// flight: its answer is not applied to the new target (review 13 P2 5).
func TestTheReadPendingIndicatorFitsEightyColumns(t *testing.T) {
	second := "cn_0193a5b2-7c4d-7e8f-9a0b-1c2d3e4f5a6c"
	client := func(t *testing.T, space string) (*readHost, model) {
		t.Helper()
		h := newReadHost(row(fullID, "ae_1", "active", "ready"), row(second, "ae_1", "active", "ready"))
		m := readsClientOn(t, h, fullID)
		m.width, m.height, m.space, m.socket = 80, 30, space, "/run/sum/host.sock"
		return h, m
	}
	fits := func(t *testing.T, m model, indicators ...string) {
		t.Helper()
		header := headerLine(m)
		if width := lipgloss.Width(header); width > 80 {
			t.Fatalf("the header is %d columns: %q", width, header)
		}
		for _, indicator := range append(indicators, "read pending") {
			if !strings.Contains(header, indicator) {
				t.Fatalf("the header does not show %q: %q", indicator, header)
			}
		}
	}
	t.Run("BesideAHostRequestInFlight", func(t *testing.T) {
		h, m := client(t, "work")
		m, _ = typeCommand(t, m, "/connection-grants "+fullID)
		held := h.answer(t, m)
		m.busy, m.busyCommand = true, "resume-connection"
		fits(t, m, "connected · host request in flight")
		m.selectedConnectionID = second
		m = update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
		if header := headerLine(m); !m.reads.inFlight || m.reads.inFlightConnection != fullID || strings.Contains(header, "read pending") || !strings.Contains(header, "host request in flight") || lipgloss.Width(header) > 80 {
			t.Fatalf("the replaced read in flight still shows as pending: %q (reads %+v)", header, m.reads)
		}
		if m.notice != "" || strings.Contains(m.View().Content, "not answered") {
			t.Fatalf("replacing the typed read wrote a notice: %q", m.notice)
		}
		if m = h.serve(t, update(t, m, held)); strings.Contains(headerLine(m), "read pending") || m.grantsFor != second {
			t.Fatalf("after the answers: header %q grants for %q", headerLine(m), m.grantsFor)
		}
	})
	t.Run("BesideALostAcknowledgement", func(t *testing.T) {
		for _, space := range []string{"work", "a-space-whose-name-takes-most-of-the-header-line"} {
			_, m := client(t, space)
			// A read typed after the loss waits behind the discarded
			// snapshot still in flight.
			m, _ = m.snapshot()
			m = lostAck(t, m, fullID)
			m, _ = typeCommand(t, m, "/connection-grants "+fullID)
			fits(t, m, "OFFLINE · mutation acknowledgment unknown")
		}
	})
}

// Review 3 finding P2 6: an inspection whose answer is discarded with the
// host leaves no custody state shown, whether it answered or timed out and
// whether or not the recovery snapshot is applied.
func TestADiscardedInspectionLeavesNoCustodyShown(t *testing.T) {
	for _, held := range []struct {
		name string
		err  error
	}{
		{"Answered", nil},
		{"TimedOut", errors.New("context deadline exceeded")},
	} {
		t.Run(held.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.custody["cn_a"] = "ready"
			m := readsClientOn(t, h, "cn_a")
			m, _ = m.wantRead(readInspection, "cn_a")
			if m = h.serve(t, m); custodyLine(m) != "Credential custody state ready" {
				t.Fatalf("setup: the inspection shows %q", custodyLine(m))
			}
			m, _ = m.wantRead(readInspection, "cn_a")
			answer := h.answer(t, m)
			answer.err = held.err
			m = update(t, m, pollResponse{err: errors.New("connection refused")})
			m = update(t, m, answer)
			if custody := custodyLine(m); custody != custodyNotRead {
				t.Fatalf("the discarded inspection leaves %q shown", custody)
			}
			h.fail["snapshot"] = &protocol.Rejection{Message: "database is locked"}
			m = h.serve(t, update(t, m, emptyPoll()))
			if custody := custodyLine(m); custody != custodyNotRead || !strings.Contains(headerLine(m), " · connected") {
				t.Fatalf("after the rejected recovery snapshot: custody %q header %q", custody, headerLine(m))
			}
		})
	}
}

// Review 3 finding P2 7, as on main: the snapshot an update poll asks for
// is an ordinary snapshot, not a background read, and when it cannot reach
// the host the header shows the host offline. It leaves the rows of a
// saved view the operator opened, and the client reads the view again,
// whose answer shows the host's evaluation of it (main replaces the view
// with the snapshot's results instead).
func TestASnapshotAfterAnUpdateIsAnOrdinarySnapshot(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m.surface = "Results"
	m, open := chosen(m, response{command: "open-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{{ID: 1, Kind: "summary", Content: "summary A"}}}})
	m = update(t, m, open)
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "note B"}, {ID: 3, Kind: "summary", Content: "summary C"}}
	h.sequence = 2
	m = update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: 2, Kind: "results"}}}})
	if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || m.reads.inFlightOrigin == readBackground {
		t.Fatalf("the update asked for no ordinary snapshot (reads %+v)", m.reads)
	}
	m = h.serve(t, m)
	if m.view == nil || m.view.KindFilter != "summary" || len(m.results) != 1 || m.results[0].ID != 3 {
		t.Fatalf("the snapshot after the update: view %+v results %+v", m.view, m.results)
	}
	h.fail["snapshot"] = errors.New("connection refused")
	h.sequence = 3
	m = h.serve(t, update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: 3, Kind: "results"}}}}))
	if header := headerLine(m); !strings.Contains(header, "OFFLINE") {
		t.Fatalf("a snapshot after an update that could not reach the host left the header %q", header)
	}
}
