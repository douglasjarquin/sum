package tui

import (
	"errors"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the fifth and sixth independent
// reviews of the ordered reads, on the model alone, with readHost standing
// in for the host.

// poll is the host's answer to the poll m sends, by the store's rule: every
// update after the sequence m shows, or a resnapshot if m is ahead.
func (h *readHost) poll(m model) pollResponse {
	if m.sequence > h.sequence {
		return pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}}
	}
	items := []store.Update{}
	for sequence := m.sequence + 1; sequence <= h.sequence; sequence++ {
		items = append(items, store.Update{Sequence: sequence, Kind: "results"})
	}
	return pollResponse{updates: &store.Updates{Items: items}}
}

// Review 5 finding P2 1: a recovery retry never moves the poll cursor past a
// result it does not show. Whatever the saved view did to the results, a
// result committed while the retry is in flight shows after the next poll,
// as on main, which sends no retry.
func TestARetryNeverMovesThePollCursorPastAResultItDoesNotShow(t *testing.T) {
	old := store.Result{ID: 1, Kind: "summary", Content: "an old summary"}
	added := store.Result{ID: 2, Kind: "summary", Content: "a new summary"}
	inspect := response{command: "inspect-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}}}
	open := response{command: "open-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{old}}}
	general := response{command: "list-results", value: protocol.Response{Results: []store.Result{old}}}
	for _, schedule := range []struct {
		name  string
		shown []response
	}{
		// The reviewer's TestReviewCursor: /view-inspect, then Results.
		{"InspectedViewThenGeneralList", []response{inspect, general}},
		{"OpenedView", []response{open}},
		{"OpenedViewThenGeneralList", []response{open, general}},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.sequence = 9
			h.results = []store.Result{old}
			m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
			m.surface = "Results"
			for _, shown := range schedule.shown {
				m = update(t, m, shown)
			}
			m.selectedResultID = old.ID
			delete(h.fail, "snapshot")
			m = update(t, m, emptyPoll())
			if !m.reads.inFlight || m.reads.inFlightOrigin != readRetry {
				t.Fatalf("setup: the poll asked for no recovery retry (reads %+v)", m.reads)
			}
			h.results, h.sequence = []store.Result{old, added}, 10
			m = h.serve(t, m)
			if m.sequence != 9 || len(m.results) != 1 || m.results[0].ID != old.ID || m.selectedResultID != old.ID {
				t.Fatalf("the retry: sequence %d results %+v selected %d", m.sequence, m.results, m.selectedResultID)
			}
			m = h.serve(t, update(t, m, h.poll(m)))
			if m.sequence != 10 || len(m.results) != 2 || !strings.Contains(m.View().Content, added.Content) {
				t.Fatalf("the result committed during the retry is not shown after the next poll: sequence %d\n%s", m.sequence, m.View().Content)
			}
			if m.detachedMutation != "" || !strings.Contains(m.notice, "resynchronized") {
				t.Fatalf("the ordinary snapshot did not resolve the lost acknowledgement: detached %q notice %q", m.detachedMutation, m.notice)
			}
		})
	}
}

// Review 6 finding P2: with no saved view as well, a recovery retry newer
// than the snapshot shown applies only the rows. It leaves the poll cursor,
// the results, the lost acknowledgement and the notice; the next poll reads
// the update it crossed and takes an ordinary snapshot, which shows the
// update and resolves the acknowledgement, after which a poll asks for
// nothing more.
func TestARecoveryRetryNewerThanTheSnapshotShownAppliesOnlyTheRows(t *testing.T) {
	old := store.Result{ID: 1, Kind: "summary", Content: "an old summary"}
	added := store.Result{ID: 2, Kind: "summary", Content: "a new summary"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence = 9
	h.results = []store.Result{old}
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m.surface = "Results"
	delete(h.fail, "snapshot")
	h.results, h.sequence = []store.Result{old, added}, 10
	h.connections = []store.Connection{row("cn_a", "ae_1", "active", "reauth_required")}
	m = retry(t, h, m)
	if m.sequence != 9 || len(m.results) != 1 || m.results[0].ID != old.ID || strings.Contains(m.View().Content, added.Content) {
		t.Fatalf("the retry applied more than the rows: sequence %d results %+v", m.sequence, m.results)
	}
	if len(m.connections) != 1 || m.connections[0].HealthState != "reauth_required" || m.reads.rowsFailed || m.reads.recover || m.view != nil {
		t.Fatalf("the retry did not apply the rows: connections %+v rows failed %t recover %t view %+v", m.connections, m.reads.rowsFailed, m.reads.recover, m.view)
	}
	if m.detachedMutation == "" || m.notice != "database is locked" || !strings.Contains(headerLine(m), "mutation acknowledgment unknown") {
		t.Fatalf("the retry resolved the lost acknowledgement or changed the notice: detached %q notice %q header %q", m.detachedMutation, m.notice, headerLine(m))
	}
	m = h.serve(t, update(t, m, h.poll(m)))
	if m.sequence != 10 || len(m.results) != 2 || !strings.Contains(m.View().Content, added.Content) {
		t.Fatalf("the update the retry crossed is not shown after the next poll: sequence %d\n%s", m.sequence, m.View().Content)
	}
	if m.detachedMutation != "" || !strings.Contains(m.notice, "resynchronized") || strings.Contains(headerLine(m), "acknowledgment unknown") {
		t.Fatalf("the ordinary snapshot did not resolve the lost acknowledgement: detached %q notice %q header %q", m.detachedMutation, m.notice, headerLine(m))
	}
	if m = update(t, m, h.poll(m)); m.reads.inFlight || m.reads.recover {
		t.Fatalf("a poll after recovery asked for another read (reads %+v)", m.reads)
	}
}

// Review 6 finding P2, the reviewer's TestReviewLateGeneral and
// TestReviewLateBoard: with no saved view, an answer to a Results or Tasks
// read that the host read before a recovery retry and the client gets after
// it never hides an update the retry read. The update shows after the next
// poll, as on main, which sends no retry, and stays shown.
func TestALateSurfaceAnswerNeverHidesAnUpdateARetryRead(t *testing.T) {
	old := store.Result{ID: 1, Kind: "summary", Content: "an old summary"}
	added := store.Result{ID: 2, Kind: "summary", Content: "a new summary"}
	first := store.WorkTask{ID: 1, Title: "first", Lifecycle: "waiting"}
	second := store.WorkTask{ID: 2, Title: "second", Lifecycle: "waiting"}
	for _, schedule := range []struct {
		name    string
		surface string
		held    response
		commit  func(h *readHost)
		shown   func(m model) bool
	}{
		{"Results", "Results",
			response{command: "list-results", value: protocol.Response{Results: []store.Result{old}}},
			func(h *readHost) { h.results = []store.Result{old, added} },
			func(m model) bool { return len(m.results) == 2 && strings.Contains(m.View().Content, added.Content) }},
		{"Tasks", "Tasks",
			response{command: "board", value: protocol.Response{Board: &store.Board{Waiting: []store.WorkTask{first}}}},
			func(h *readHost) { h.board = &store.Board{Waiting: []store.WorkTask{first, second}} },
			func(m model) bool {
				return m.board != nil && len(m.board.Waiting) == 2 && strings.Contains(m.View().Content, "Waiting on you (2)")
			}},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.sequence = 9
			h.results = []store.Result{old}
			h.board = &store.Board{Waiting: []store.WorkTask{first}}
			m := readsClientOn(t, h, "cn_a")
			m = update(t, m, pollResponse{err: errors.New("connection refused")})
			h.fail["snapshot"] = &protocol.Rejection{Message: "database is locked"}
			if m = h.serve(t, update(t, m, emptyPoll())); !m.reads.recover {
				t.Fatalf("setup: the recovery snapshot was not rejected (reads %+v)", m.reads)
			}
			// The surface read is the held answer: the host reads it now.
			m, _ = m.gotoSurface(schedule.surface)
			delete(h.fail, "snapshot")
			if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightOrigin != readRetry {
				t.Fatalf("setup: the poll asked for no recovery retry (reads %+v)", m.reads)
			}
			schedule.commit(h)
			h.sequence = 10
			m = update(t, h.serve(t, m), schedule.held)
			for poll := range 3 {
				if m = h.serve(t, update(t, m, h.poll(m))); m.sequence != 10 || !schedule.shown(m) {
					t.Fatalf("poll %d: the update the retry read is not shown: sequence %d\n%s", poll+1, m.sequence, m.View().Content)
				}
			}
		})
	}
}

// With a quiet host, nothing is committed after the snapshot shown, so the
// cursor never lags and no update asks for an ordinary snapshot. The retry
// at the sequence shown is what resolves the lost acknowledgement, and once
// it has, a poll asks for nothing more.
func TestAQuietHostResolvesTheLostAcknowledgementAtTheRetry(t *testing.T) {
	old := store.Result{ID: 1, Kind: "summary", Content: "an old summary"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence = 9
	h.results = []store.Result{old}
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m.surface = "Results"
	delete(h.fail, "snapshot")
	m = retry(t, h, m)
	if m.sequence != 9 || m.reads.recover || m.reads.rowsFailed || m.detachedMutation != "" || strings.Contains(headerLine(m), "acknowledgment unknown") || m.notice != "database is locked" {
		t.Fatalf("the retry at the sequence shown did not recover: sequence %d recover %t rows failed %t detached %q notice %q header %q", m.sequence, m.reads.recover, m.reads.rowsFailed, m.detachedMutation, m.notice, headerLine(m))
	}
	for poll := range 3 {
		if m = update(t, m, h.poll(m)); m.reads.inFlight || m.reads.recover {
			t.Fatalf("poll %d after recovery asked for another read (reads %+v)", poll+1, m.reads)
		}
	}
}

// A recovery retry at the sequence shown crosses no update, so with a saved
// view open it keeps the view's results and still resolves the lost
// acknowledgement, without changing the notice.
func TestARecoveryRetryAtTheShownSequenceKeepsTheViewAndRecovers(t *testing.T) {
	summary := store.Result{ID: 1, Kind: "summary", Content: "a summary"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.results = []store.Result{summary, {ID: 2, Kind: "note", Content: "a note"}}
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m.surface = "Results"
	m = update(t, m, response{command: "open-view", value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{summary}}})
	m.notice = "database is locked"
	delete(h.fail, "snapshot")
	m = retry(t, h, m)
	if m.sequence != 1 || m.reads.recover || m.detachedMutation != "" || m.notice != "database is locked" {
		t.Fatalf("the retry did not recover: sequence %d recover %t detached %q notice %q", m.sequence, m.reads.recover, m.detachedMutation, m.notice)
	}
	if len(m.results) != 1 || m.results[0].ID != summary.ID || strings.Contains(m.View().Content, "a note") {
		t.Fatalf("the retry replaced the saved view's results: %+v", m.results)
	}
}

// A recovery retry older than the snapshot shown, from a host behind the
// client, applies nothing and resolves nothing, so the snapshot stays owed.
// The next poll, by the store's rule, tells the client to resnapshot, and
// that ordinary snapshot recovers; a poll after it asks for nothing more.
func TestARecoveryRetryOlderThanTheSnapshotShownWaitsForTheResnapshot(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence = 9
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	delete(h.fail, "snapshot")
	h.sequence = 1
	h.connections = []store.Connection{row("cn_a", "ae_1", "active", "reauth_required")}
	m = retry(t, h, m)
	if m.sequence != 9 || m.detachedMutation == "" || !m.reads.recover || !m.reads.rowsFailed || m.connections[0].HealthState != "ready" || m.notice != "database is locked" {
		t.Fatalf("the older retry: sequence %d detached %q recover %t rows failed %t connections %+v notice %q", m.sequence, m.detachedMutation, m.reads.recover, m.reads.rowsFailed, m.connections, m.notice)
	}
	m = h.serve(t, update(t, m, h.poll(m)))
	if m.sequence != 1 || m.detachedMutation != "" || m.reads.recover || m.reads.rowsFailed || !strings.Contains(m.notice, "resynchronized") || m.connections[0].HealthState != "reauth_required" {
		t.Fatalf("the resnapshot did not recover: sequence %d detached %q recover %t rows failed %t notice %q", m.sequence, m.detachedMutation, m.reads.recover, m.reads.rowsFailed, m.notice)
	}
	if m = update(t, m, h.poll(m)); m.reads.inFlight || m.reads.recover {
		t.Fatalf("a poll after recovery asked for another read (reads %+v)", m.reads)
	}
}
