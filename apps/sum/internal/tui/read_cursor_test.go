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
// in for the host. The reviews found them in a recovery snapshot retry that
// is gone; they now state the behavior main has.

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

// Review 5 finding P2 1, the reviewer's TestReviewCursor, as on main: after
// a rejected recovery snapshot a poll with no update sends no snapshot, so
// nothing moves the poll cursor. Whatever the saved view did to the
// results, a result committed after that poll shows at the next poll's
// ordinary snapshot, which also resolves the lost acknowledgement.
func TestARejectedRecoverySnapshotNeverHidesAResultCommittedLater(t *testing.T) {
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
				if resultsRequest(shown.command) {
					m, shown = chosen(m, shown)
				}
				m = update(t, m, shown)
			}
			m.selectedResultID = old.ID
			delete(h.fail, "snapshot")
			m = quietPoll(t, h, m)
			h.results, h.sequence = []store.Result{old, added}, 10
			if m.sequence != 9 || len(m.results) != 1 || m.results[0].ID != old.ID || m.selectedResultID != old.ID {
				t.Fatalf("the quiet poll: sequence %d results %+v selected %d", m.sequence, m.results, m.selectedResultID)
			}
			m = h.serve(t, update(t, m, h.poll(m)))
			if m.sequence != 10 || len(m.results) != 2 || !strings.Contains(m.View().Content, added.Content) {
				t.Fatalf("the result committed after the quiet poll is not shown after the next poll: sequence %d\n%s", m.sequence, m.View().Content)
			}
			if m.detachedMutation != "" || !strings.Contains(m.notice, "resynchronized") {
				t.Fatalf("the ordinary snapshot did not resolve the lost acknowledgement: detached %q notice %q", m.detachedMutation, m.notice)
			}
		})
	}
}

// Review 6 finding P2, the reviewer's TestReviewLateGeneral and
// TestReviewLateBoard, as on main: after a rejected recovery snapshot, an
// answer to a Results or Tasks read that the host read before an update and
// the client gets after a poll with no update lands at the old cursor. The
// next poll reads the update and takes an ordinary snapshot, which shows it,
// and it stays shown.
func TestALateSurfaceAnswerAfterARejectedRecoverySnapshotHidesNoUpdate(t *testing.T) {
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
			if m = h.serve(t, update(t, m, emptyPoll())); !m.reads.rowsFailed || m.sequence != 9 {
				t.Fatalf("setup: the recovery snapshot was not rejected (reads %+v)", m.reads)
			}
			// The surface read is the held answer: the host reads it now.
			m, _ = m.gotoSurface(schedule.surface)
			delete(h.fail, "snapshot")
			m = quietPoll(t, h, m)
			schedule.commit(h)
			h.sequence = 10
			m = update(t, m, schedule.held)
			for poll := range 3 {
				if m = h.serve(t, update(t, m, h.poll(m))); m.sequence != 10 || !schedule.shown(m) {
					t.Fatalf("poll %d: the update is not shown: sequence %d\n%s", poll+1, m.sequence, m.View().Content)
				}
			}
		})
	}
}

// As on main, a quiet host sends no update after a rejected recovery
// snapshot, so no poll asks for another and the acknowledgement stays
// unknown, with the rejection still shown, however many polls succeed. The
// operator's refresh takes the snapshot that resolves it.
func TestAfterARejectedRecoverySnapshotRefreshResolvesTheLostAcknowledgement(t *testing.T) {
	old := store.Result{ID: 1, Kind: "summary", Content: "an old summary"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence = 9
	h.results = []store.Result{old}
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m.surface = "Results"
	delete(h.fail, "snapshot")
	for poll := range 3 {
		if m = quietPoll(t, h, m); m.sequence != 9 || m.detachedMutation == "" || !strings.Contains(headerLine(m), "acknowledgment unknown") || m.notice != "database is locked" {
			t.Fatalf("poll %d: sequence %d detached %q notice %q header %q", poll+1, m.sequence, m.detachedMutation, m.notice, headerLine(m))
		}
	}
	m = update(t, m, ctrlKey('r'))
	if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("Ctrl+R asked for no snapshot (reads %+v)", m.reads)
	}
	if m = h.serve(t, m); m.detachedMutation != "" || strings.Contains(headerLine(m), "acknowledgment unknown") || !strings.Contains(m.notice, "resynchronized") {
		t.Fatalf("the refresh did not resolve the lost acknowledgement: detached %q notice %q header %q", m.detachedMutation, m.notice, headerLine(m))
	}
	if m = update(t, m, h.poll(m)); m.reads.inFlight {
		t.Fatalf("a poll after the refresh asked for another read (reads %+v)", m.reads)
	}
}
