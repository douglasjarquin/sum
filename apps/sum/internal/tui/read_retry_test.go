package tui

import (
	"errors"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the fourth independent review of the
// ordered reads, on the model alone, with readHost standing in for the host.
// The review found its first two schedules in a recovery snapshot retry that
// is gone; they now state the behavior main has.

// rejectedRecovery loses a pause's acknowledgement and has the host reject
// the recovery snapshot the reconnection asks for. The rejection reaches the
// host, so, as on main, the client shows it connected and owes it nothing
// more: the acknowledgement stays unknown and the rows are marked failed.
func rejectedRecovery(t *testing.T, h *readHost, m model) model {
	t.Helper()
	m = lostAck(t, m, "cn_a")
	h.fail["snapshot"] = &protocol.Rejection{Message: "database is locked"}
	m = update(t, m, emptyPoll())
	if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("setup: the reconnection asked for no snapshot (reads %+v)", m.reads)
	}
	m = h.serve(t, m)
	if m.detachedMutation == "" || m.notice != "database is locked" || !m.reads.rowsFailed || !strings.Contains(headerLine(m), " · connected") {
		t.Fatalf("setup: the recovery snapshot was not rejected: detached %q notice %q rows failed %t header %q", m.detachedMutation, m.notice, m.reads.rowsFailed, headerLine(m))
	}
	return m
}

// quietPoll delivers a poll with no update and answers every read the
// client sends after it. It fails if the client asks for a snapshot: as on
// main, after a rejected recovery snapshot only an update, another loss or
// the operator asks for one.
func quietPoll(t *testing.T, h *readHost, m model) model {
	t.Helper()
	m = update(t, m, emptyPoll())
	for range 16 {
		if m.reads.wanted[readSnapshot] || (m.reads.inFlight && m.reads.inFlightKind == readSnapshot) {
			t.Fatalf("a poll with no update asked for a snapshot (reads %+v)", m.reads)
		}
		if !m.reads.inFlight {
			return m
		}
		m = update(t, m, h.answer(t, m))
	}
	t.Fatalf("the client kept sending reads (reads %+v)", m.reads)
	return m
}

func updatePoll(sequence int64) pollResponse {
	return pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: sequence, Kind: "results"}}}}
}

// Review 4 finding P2 1, the reviewer's TestReviewRetryView, as on main: a
// poll with no update after a rejected recovery snapshot sends no snapshot,
// so a saved view the operator opened since keeps its results and
// selection. The next poll's update takes an ordinary snapshot, which
// resolves the lost acknowledgement; it leaves the view's rows, and the
// client reads the view again, which shows the summary committed since
// (main replaces the view with the snapshot's results instead).
func TestARejectedRecoverySnapshotIsNotSentAgainOverASavedView(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.results = []store.Result{{ID: 1, Kind: "summary", Content: "a summary"}}
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m.surface = "Results"
	m, open := chosen(m, response{command: "open-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{{ID: 1, Kind: "summary", Content: "a summary"}}}})
	m = update(t, m, open)
	m.selectedResultID = 1
	delete(h.fail, "snapshot")
	// The poll sampled the host before it committed the note and a
	// summary.
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "a note"}, {ID: 3, Kind: "summary", Content: "a new summary"}}
	h.sequence = 2
	m = quietPoll(t, h, m)
	if m.sequence != 1 || m.detachedMutation == "" {
		t.Fatalf("the quiet poll changed the sequence or the lost acknowledgement: sequence %d detached %q", m.sequence, m.detachedMutation)
	}
	if len(m.results) != 1 || m.results[0].ID != 1 || m.view == nil || m.view.KindFilter != "summary" || m.selectedResultID != 1 || strings.Contains(m.View().Content, "a note") {
		t.Fatalf("the quiet poll replaced the saved view: results %+v view %+v selected %d\n%s", m.results, m.view, m.selectedResultID, m.View().Content)
	}
	if m = h.serve(t, update(t, m, h.poll(m))); len(m.results) != 1 || m.results[0].ID != 3 || m.view == nil || m.view.Name != "summaries" || m.sequence != 2 || m.detachedMutation != "" || !strings.Contains(m.notice, "resynchronized") {
		t.Fatalf("the snapshot after an update is not ordinary: results %+v sequence %d detached %q notice %q", m.results, m.sequence, m.detachedMutation, m.notice)
	}
}

// Review 4 finding P2 2, the reviewer's TestReviewRetryWarning, as on main:
// polls with no update after a rejected recovery snapshot leave the notice
// the operator got since, whether the connection list they read again is
// rejected or applied. The rows stay marked until a list is applied, and the
// acknowledgement stays unknown until an ordinary snapshot resolves it.
func TestARejectedRecoverySnapshotLeavesTheOperatorsNotice(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m, _ = typeCommand(t, m, "/connection-pause cn_a")
	m = update(t, m, response{command: "pause-connection", connectionID: "cn_a", mutation: true, interactive: true, err: &protocol.Rejection{Message: "pause rejected"}})
	if m.notice != "pause rejected" {
		t.Fatalf("setup: notice %q", m.notice)
	}
	h.fail["list-connections"] = &protocol.Rejection{Message: "database is locked"}
	if m = quietPoll(t, h, m); m.notice != "pause rejected" || !m.reads.rowsFailed || m.detachedMutation == "" {
		t.Fatalf("the quiet poll with a rejected list: notice %q rows failed %t detached %q", m.notice, m.reads.rowsFailed, m.detachedMutation)
	}
	if surface := m.View().Content; !strings.Contains(surface, "pause rejected") || !strings.Contains(surface, staleRows) {
		t.Fatalf("the rejected list is not shown as the docs say:\n%s", surface)
	}
	delete(h.fail, "snapshot")
	delete(h.fail, "list-connections")
	if m = quietPoll(t, h, m); m.notice != "pause rejected" || m.reads.rowsFailed || m.detachedMutation == "" {
		t.Fatalf("the quiet poll with an applied list: notice %q rows failed %t detached %q", m.notice, m.reads.rowsFailed, m.detachedMutation)
	}
	h.sequence = 2
	if m = h.serve(t, update(t, m, updatePoll(2))); m.detachedMutation != "" || !strings.Contains(m.notice, "resynchronized") {
		t.Fatalf("the snapshot after an update is not ordinary: detached %q notice %q", m.detachedMutation, m.notice)
	}
}

// Review 4 finding P2 3: a revocation the client makes discards a grant
// list of that connection in flight even while another connection is the
// grant-list target, so asking for the first connection again never shows
// the earlier list.
func TestAGrantChangeDiscardsAListOfItsConnectionWhateverTheTarget(t *testing.T) {
	grant := store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1", ActionID: "notion.read_page", GrantKind: "standing"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready"))
	h.grants["cn_a"] = []store.ConnectionGrant{grant}
	m := readsClientOn(t, h, "cn_a")
	m, _ = typeCommand(t, m, "/connection-grants cn_a")
	held := h.answer(t, m)
	m, _ = typeCommand(t, m, "/connection-grants cn_b")
	revoked := grant
	revoked.RevokedAt = 1
	h.grants["cn_a"] = []store.ConnectionGrant{revoked}
	m = update(t, m, response{command: "revoke-connection-grant", connectionID: "cn_a", mutation: true, interactive: true, value: protocol.Response{ConnectionGrant: &revoked}})
	m, _ = typeCommand(t, m, "/connection-grants cn_a")
	m = update(t, m, held)
	if line := grantLine(m, grant); strings.HasPrefix(line, "Grant live ") {
		t.Fatalf("the list read before the revocation is shown after it: %q", line)
	}
	if m = h.serve(t, m); !strings.HasPrefix(grantLine(m, grant), "Grant revoked ") {
		t.Fatalf("the revocation is not shown once the reads settle:\n%s", m.View().Content)
	}
}

// Review 4 finding P2 4: a list discarded with the host is recorded as a
// failed read, so the rows or grants it would have replaced never look
// current while the recovery snapshot is in flight.
func TestAReadDiscardedWithTheHostMarksWhatItWouldHaveReplaced(t *testing.T) {
	timedOut := errors.New("context deadline exceeded")
	t.Run("Rows", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m, _ = m.wantRead(readList, "")
		held := h.answer(t, m)
		held.err = timedOut
		m = update(t, m, pollResponse{err: errors.New("connection refused")})
		m = update(t, update(t, m, held), emptyPoll())
		if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || !strings.Contains(headerLine(m), " · connected") {
			t.Fatalf("setup: the reconnection: header %q (reads %+v)", headerLine(m), m.reads)
		}
		for _, surface := range []string{"Thread", "Connections"} {
			m.surface = surface
			if content := m.View().Content; !strings.Contains(content, staleRows) || !strings.Contains(content, "health ready") {
				t.Fatalf("%s shows the rows the discarded list would have replaced as current:\n%s", surface, content)
			}
		}
		if m = h.serve(t, m); strings.Contains(m.View().Content, staleRows) {
			t.Fatalf("the applied recovery snapshot left the rows marked:\n%s", m.View().Content)
		}
	})
	t.Run("Grants", func(t *testing.T) {
		grant := store.ConnectionGrant{GrantID: "cg_a", ConnectionID: "cn_a", AccountEpoch: "ae_1"}
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		h.grants["cn_a"] = []store.ConnectionGrant{grant}
		m := readsClientOn(t, h, "cn_a")
		m, _ = m.wantRead(readGrants, "cn_a")
		if m = h.serve(t, m); !strings.HasPrefix(grantLine(m, grant), "Grant live ") {
			t.Fatalf("setup: the grant is not shown:\n%s", m.View().Content)
		}
		m, _ = m.wantRead(readGrants, "cn_a")
		held := h.answer(t, m)
		held.err = timedOut
		m = update(t, m, pollResponse{err: errors.New("connection refused")})
		m = update(t, update(t, m, held), emptyPoll())
		if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
			t.Fatalf("setup: the reconnection asked for no snapshot (reads %+v)", m.reads)
		}
		if surface := m.View().Content; grantLine(m, grant) != "" || !strings.Contains(surface, "Grants unknown") {
			t.Fatalf("the grants the discarded list would have replaced are shown as current:\n%s", surface)
		}
		if m = h.serve(t, m); !strings.HasPrefix(grantLine(m, grant), "Grant live ") || strings.Contains(m.View().Content, "Grants unknown") {
			t.Fatalf("the grants are not read again after the recovery snapshot:\n%s", m.View().Content)
		}
	})
}

// Review 4 finding P2 4: the Thread marks failed rows only beside rows it
// shows; Connections says the read failed even with no rows.
func TestTheThreadMarksOnlyRowsItShows(t *testing.T) {
	h := newReadHost()
	h.fail["snapshot"] = &protocol.Rejection{Message: "database is locked"}
	m := readsClient()
	m, _ = m.snapshot()
	if m = h.serve(t, m); !m.reads.rowsFailed {
		t.Fatal("setup: the rejected snapshot did not mark the rows failed")
	}
	m.surface = "Thread"
	if thread := m.View().Content; strings.Contains(thread, staleRows) {
		t.Fatalf("the Thread marks rows it does not show:\n%s", thread)
	}
	m.surface = "Connections"
	if surface := m.View().Content; !strings.Contains(surface, staleRows) || !strings.Contains(surface, "No connections") {
		t.Fatalf("Connections does not say the read failed:\n%s", surface)
	}
}

// Review 4 finding P3 1: a snapshot older than the one shown is not
// applied, so it neither resolves a lost acknowledgement nor says the
// projection was resynchronized.
//
// This exercises the applySnapshot guard in isolation, with a synthetic
// answer: readHost stamps no known sequence, which the client's request
// does (request), so this answer carries 0 where the request the client
// sent at 9 carries 9. The real answer to that request at 1 starts a new
// history and applies (review 29 finding P3 1:
// TestASnapshotBelowWhatTheClientKnewWhenSentResolvesTheLostAcknowledgement).
func TestASnapshotOlderThanTheOneShownResolvesNothing(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence = 9
	m := lostAck(t, readsClientOn(t, h, "cn_a"), "cn_a")
	h.sequence = 1
	m, _ = m.snapshot()
	if m = h.serve(t, m); m.sequence != 9 || m.detachedMutation == "" || !strings.Contains(headerLine(m), "acknowledgment unknown") || strings.Contains(m.notice, "resynchronized") {
		t.Fatalf("the older snapshot: sequence %d detached %q notice %q header %q", m.sequence, m.detachedMutation, m.notice, headerLine(m))
	}
}

// Review 4 finding P3 2: at 80 columns, with IDs as long as the store makes
// them, a grant line shows whether the grant is revoked, and a connection
// row shows its health.
func TestGrantStateAndHealthFitEightyColumns(t *testing.T) {
	grantID := "cg_0193a5b2-7c4d-7e8f-9a0b-1c2d3e4f5a6b"
	grant := store.ConnectionGrant{GrantID: grantID, ConnectionID: fullID, AccountEpoch: "ae_0193a5b2-7c4d-7e8f-9a0b-1c2d3e4f5a6b", ActionID: "notion.read_page", GrantKind: "standing", RevokedAt: 1}
	h := newReadHost(row(fullID, grant.AccountEpoch, "reauth_required", "reauth_required"))
	h.grants[fullID] = []store.ConnectionGrant{grant}
	m := readsClientOn(t, h, fullID)
	m.width, m.height = 80, 30
	m, _ = m.wantRead(readGrants, fullID)
	m = h.serve(t, m)
	var row, line string
	for _, shown := range strings.Split(m.View().Content, "\n") {
		if lipgloss.Width(shown) > 80 {
			t.Fatalf("a line is wider than 80 columns: %q", shown)
		}
		switch shown = strings.TrimSpace(shown); {
		case strings.HasPrefix(shown, "> "+fullID):
			row = shown
		case strings.HasPrefix(shown, "Grant "):
			line = shown
		}
	}
	if !strings.Contains(row, " · health reauth_required") {
		t.Fatalf("the connection row does not show its health: %q", row)
	}
	if !strings.HasPrefix(line, "Grant revoked · "+grantID) {
		t.Fatalf("the grant line does not show the revocation: %q", line)
	}
}
