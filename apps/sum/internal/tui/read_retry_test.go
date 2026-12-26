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

// rejectedRecovery loses a pause's acknowledgement and has the host reject
// the recovery snapshot the reconnection asks for, so a snapshot is still
// owed.
func rejectedRecovery(t *testing.T, h *readHost, m model) model {
	t.Helper()
	m = lostAck(t, m, "cn_a")
	h.fail["snapshot"] = &protocol.Rejection{Message: "database is locked"}
	m = h.serve(t, update(t, m, emptyPoll()))
	if !m.reads.recover || m.detachedMutation == "" || m.notice != "database is locked" {
		t.Fatalf("setup: the recovery snapshot was not rejected: recover %t detached %q notice %q", m.reads.recover, m.detachedMutation, m.notice)
	}
	return m
}

// retry answers the recovery snapshot the next poll with no update asks for
// again.
func retry(t *testing.T, h *readHost, m model) model {
	t.Helper()
	m = update(t, m, emptyPoll())
	if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || m.reads.inFlightOrigin != readRetry {
		t.Fatalf("the poll asked for no recovery retry (reads %+v)", m.reads)
	}
	return h.serve(t, m)
}

func updatePoll(sequence int64) pollResponse {
	return pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: sequence, Kind: "results"}}}}
}

// Review 4 finding P2 1: a recovery retry keeps a saved view the operator
// opened after the loss, with its results and selection. Newer than the
// snapshot shown, it leaves the poll cursor and the lost acknowledgement
// (review 5 finding P2 1), so the next poll's update takes an ordinary
// snapshot, which replaces the results and resolves it.
func TestARecoveryRetryKeepsASavedViewOpenedSinceTheLoss(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.results = []store.Result{{ID: 1, Kind: "summary", Content: "a summary"}}
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m.surface = "Results"
	m = update(t, m, response{command: "open-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{{ID: 1, Kind: "summary", Content: "a summary"}}}})
	m.selectedResultID = 1
	delete(h.fail, "snapshot")
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "a note"}}
	h.sequence = 2
	m = retry(t, h, m)
	if m.sequence != 1 || m.detachedMutation == "" {
		t.Fatalf("the retry kept the view's results at a newer sequence: sequence %d detached %q", m.sequence, m.detachedMutation)
	}
	if len(m.results) != 1 || m.results[0].ID != 1 || m.view == nil || m.view.KindFilter != "summary" || m.selectedResultID != 1 || strings.Contains(m.View().Content, "a note") {
		t.Fatalf("the retry replaced the saved view: results %+v view %+v selected %d\n%s", m.results, m.view, m.selectedResultID, m.View().Content)
	}
	if m = h.serve(t, update(t, m, h.poll(m))); len(m.results) != 1 || m.results[0].ID != 2 || m.sequence != 2 || m.detachedMutation != "" || !strings.Contains(m.notice, "resynchronized") {
		t.Fatalf("the snapshot after an update is not ordinary: results %+v sequence %d detached %q notice %q", m.results, m.sequence, m.detachedMutation, m.notice)
	}
}

// Review 4 finding P2 2: a recovery retry, rejected or applied, leaves the
// notice the operator got after the loss. A rejected retry keeps the rows
// marked and the snapshot owed; an applied one resolves the lost
// acknowledgement. The snapshot an update asks for stays ordinary.
func TestARecoveryRetryKeepsTheNoticeTheOperatorGotSinceTheLoss(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m, _ = typeCommand(t, m, "/connection-pause cn_a")
	m = update(t, m, response{command: "pause-connection", connectionID: "cn_a", mutation: true, interactive: true, err: &protocol.Rejection{Message: "pause rejected"}})
	if m.notice != "pause rejected" {
		t.Fatalf("setup: notice %q", m.notice)
	}
	if m = retry(t, h, m); m.notice != "pause rejected" || !m.reads.recover || !m.reads.rowsFailed || m.detachedMutation == "" {
		t.Fatalf("the rejected retry: notice %q recover %t rows failed %t detached %q", m.notice, m.reads.recover, m.reads.rowsFailed, m.detachedMutation)
	}
	if surface := m.View().Content; !strings.Contains(surface, "pause rejected") || !strings.Contains(surface, staleRows) {
		t.Fatalf("the rejected retry is not shown as the docs say:\n%s", surface)
	}
	delete(h.fail, "snapshot")
	if m = retry(t, h, m); m.notice != "pause rejected" || m.reads.recover || m.reads.rowsFailed || m.detachedMutation != "" {
		t.Fatalf("the applied retry: notice %q recover %t rows failed %t detached %q", m.notice, m.reads.recover, m.reads.rowsFailed, m.detachedMutation)
	}
	h.sequence = 2
	if m = h.serve(t, update(t, m, updatePoll(2))); m.notice != "" {
		t.Fatalf("the snapshot after an update is not ordinary: notice %q", m.notice)
	}
}

// A recovery retry that cannot reach the host shows it offline, as any
// snapshot does, and leaves the notice as a poll with no update would.
func TestARecoveryRetryThatCannotReachTheHostShowsItOffline(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	h.fail["snapshot"] = errors.New("connection refused")
	if m = retry(t, h, m); !strings.Contains(headerLine(m), "OFFLINE") || m.notice != "database is locked" || !m.reads.recover {
		t.Fatalf("the unreachable retry: header %q notice %q recover %t", headerLine(m), m.notice, m.reads.recover)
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
func TestASnapshotOlderThanTheOneShownResolvesNothing(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence = 9
	m := lostAck(t, readsClientOn(t, h, "cn_a"), "cn_a")
	h.sequence = 1
	m, _ = m.snapshot()
	if m = h.serve(t, m); m.sequence != 9 || m.detachedMutation == "" || !m.reads.recover || strings.Contains(m.notice, "resynchronized") {
		t.Fatalf("the older snapshot: sequence %d detached %q recover %t notice %q", m.sequence, m.detachedMutation, m.reads.recover, m.notice)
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
