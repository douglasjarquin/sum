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

// Review 3 finding P2 2: the reads that follow a recovery snapshot never
// replace its mutation warning, even when a typed read's target is gone.
func TestTheMutationRecoveryWarningOutlivesTheReadsAfterIt(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m, _ = typeCommand(t, m, "/connection-grants cn_absent")
	held := h.answer(t, m)
	m = lostAck(t, m, "cn_a")
	m = update(t, m, emptyPoll())
	m = h.serve(t, update(t, m, held))
	want := "pause-connection was not acknowledged by the host; authoritative host projection resynchronized"
	if m.notice != want || !strings.Contains(m.View().Content, want) {
		t.Fatalf("the recovery warning was replaced: notice %q\n%s", m.notice, m.View().Content)
	}
}

// Review 3 finding P2 3: after the host is lost, only an applied snapshot
// recovers. A read discarded with the host is not sent again, and a list
// answered before the snapshot neither shows the host as connected nor
// resolves a mutation whose acknowledgement was lost.
func TestOnlyASnapshotRecoversFromALostHost(t *testing.T) {
	resolved := func(t *testing.T, m model) {
		t.Helper()
		if m.detachedMutation != "" || !strings.Contains(m.notice, "authoritative host projection resynchronized") || m.reads.recover {
			t.Fatalf("the snapshot did not resolve the lost acknowledgement: detached %q notice %q", m.detachedMutation, m.notice)
		}
		if header := headerLine(m); !strings.Contains(header, " · connected") {
			t.Fatalf("the applied snapshot left the header %q", header)
		}
	}
	t.Run("TypedListHeldAcrossTheLoss", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m, _ = typeCommand(t, m, "/connections")
		held := h.answer(t, m)
		m = lostAck(t, m, "cn_a")
		if m = update(t, m, held); m.reads.inFlight {
			t.Fatalf("the typed read discarded with the host was sent again (reads %+v)", m.reads)
		}
		if header := headerLine(m); !strings.Contains(header, "OFFLINE") || strings.Contains(header, "read pending") || m.detachedMutation == "" {
			t.Fatalf("the discarded answer changed the recovery: header %q detached %q", header, m.detachedMutation)
		}
		m = update(t, m, emptyPoll())
		if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
			t.Fatalf("the reconnection asked for no snapshot (reads %+v)", m.reads)
		}
		resolved(t, h.serve(t, m))
	})
	t.Run("TypedListHeldAcrossAFailedPoll", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m, _ = typeCommand(t, m, "/connections")
		held := h.answer(t, m)
		m = update(t, m, pollResponse{err: errors.New("connection refused")})
		if m = update(t, m, held); m.reads.inFlight || !strings.Contains(headerLine(m), "OFFLINE") {
			t.Fatalf("the typed read discarded with the host: header %q (reads %+v)", headerLine(m), m.reads)
		}
		m = update(t, m, emptyPoll())
		if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
			t.Fatalf("the reconnection asked for no snapshot (reads %+v)", m.reads)
		}
		if m = h.serve(t, m); m.reads.recover || !strings.Contains(headerLine(m), " · connected") {
			t.Fatalf("the applied snapshot did not recover: header %q (reads %+v)", headerLine(m), m.reads)
		}
	})
	t.Run("ListAnsweredWhileOffline", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m, _ = m.wantRead(readInspection, "cn_a")
		held := h.answer(t, m)
		m, _ = typeCommand(t, m, "/connections")
		m = lostAck(t, m, "cn_a")
		m = update(t, m, held)
		if !m.reads.inFlight || m.reads.inFlightKind != readList {
			t.Fatalf("setup: the typed list was not sent after the discarded inspection (reads %+v)", m.reads)
		}
		m = update(t, m, h.answer(t, m))
		if header := headerLine(m); !strings.Contains(header, "OFFLINE") || m.detachedMutation == "" || !m.reads.recover {
			t.Fatalf("a list answered after the loss recovered: header %q detached %q recover %t", header, m.detachedMutation, m.reads.recover)
		}
		resolved(t, h.serve(t, update(t, m, emptyPoll())))
	})
	t.Run("ListAnsweredAfterARejectedRecoverySnapshot", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m = lostAck(t, m, "cn_a")
		h.fail["snapshot"] = &protocol.Rejection{Message: "database is locked"}
		m = h.serve(t, update(t, m, emptyPoll()))
		delete(h.fail, "snapshot")
		m, _ = typeCommand(t, m, "/connections")
		m = h.serve(t, m)
		if m.detachedMutation == "" || !m.reads.recover {
			t.Fatalf("a list resolved the lost acknowledgement: detached %q recover %t", m.detachedMutation, m.reads.recover)
		}
		m = update(t, m, emptyPoll())
		if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || m.reads.inFlightOrigin != readRetry {
			t.Fatalf("the poll after the list asked for no retry (reads %+v)", m.reads)
		}
		// A retry resolves the lost acknowledgement, and like a poll with no
		// update it leaves the notice as it was.
		m.notice = "pause rejected"
		if m = h.serve(t, m); m.detachedMutation != "" || m.reads.recover || m.notice != "pause rejected" || !strings.Contains(headerLine(m), " · connected") {
			t.Fatalf("the retry: detached %q recover %t notice %q header %q", m.detachedMutation, m.reads.recover, m.notice, headerLine(m))
		}
	})
}

// Review 3 finding P2 4: at 80 columns, with connection IDs as long as the
// store makes them, the header shows a typed read as pending beside every
// other indicator, and replacing that read with Enter writes no notice.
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
		fits(t, m, "host request in flight")
		if m.notice != "" || strings.Contains(m.View().Content, "not answered") {
			t.Fatalf("replacing the typed read wrote a notice: %q", m.notice)
		}
		if m = h.serve(t, update(t, m, held)); strings.Contains(headerLine(m), "read pending") {
			t.Fatalf("the typed read still shows as pending after its answer: %q", headerLine(m))
		}
	})
	t.Run("BesideALostAcknowledgement", func(t *testing.T) {
		for _, space := range []string{"work", "a-space-whose-name-takes-most-of-the-header-line"} {
			_, m := client(t, space)
			// A snapshot in flight keeps the typed read wanted across the loss.
			m, _ = m.snapshot()
			m, _ = typeCommand(t, m, "/connection-grants "+fullID)
			m = lostAck(t, m, fullID)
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
// is an ordinary snapshot, not a background read. It replaces the results
// a saved view shows, and when it cannot reach the host the header shows
// the host offline.
func TestASnapshotAfterAnUpdateIsAnOrdinarySnapshot(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m.surface = "Results"
	m = update(t, m, response{command: "open-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{{ID: 1, Kind: "summary", Content: "summary A"}}}})
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "note B"}}
	h.sequence = 2
	m = update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: 2, Kind: "results"}}}})
	if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || m.reads.inFlightOrigin == readBackground {
		t.Fatalf("the update asked for no ordinary snapshot (reads %+v)", m.reads)
	}
	m = h.serve(t, m)
	if m.view == nil || m.view.KindFilter != "summary" || len(m.results) != 1 || m.results[0].ID != 2 {
		t.Fatalf("the snapshot after the update: view %+v results %+v", m.view, m.results)
	}
	h.fail["snapshot"] = errors.New("connection refused")
	h.sequence = 3
	m = h.serve(t, update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: 3, Kind: "results"}}}}))
	if header := headerLine(m); !strings.Contains(header, "OFFLINE") {
		t.Fatalf("a snapshot after an update that could not reach the host left the header %q", header)
	}
}
