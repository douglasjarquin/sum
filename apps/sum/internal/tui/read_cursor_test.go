package tui

import (
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the fifth independent review of the
// ordered reads, on the model alone, with readHost standing in for the host.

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

// With no saved view, a recovery retry newer than the snapshot shown applies
// everything it read, results included, so it moves the cursor past only
// updates it shows, and it resolves the lost acknowledgement without
// changing the notice.
func TestARecoveryRetryWithNoSavedViewShowsEveryUpdateItCrosses(t *testing.T) {
	old := store.Result{ID: 1, Kind: "summary", Content: "an old summary"}
	added := store.Result{ID: 2, Kind: "summary", Content: "a new summary"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence = 9
	h.results = []store.Result{old}
	m := rejectedRecovery(t, h, readsClientOn(t, h, "cn_a"))
	m.surface = "Results"
	delete(h.fail, "snapshot")
	h.results, h.sequence = []store.Result{old, added}, 10
	m = retry(t, h, m)
	if m.sequence != 10 || len(m.results) != 2 || !strings.Contains(m.View().Content, added.Content) {
		t.Fatalf("the retry crossed an update it does not show: sequence %d\n%s", m.sequence, m.View().Content)
	}
	if m.reads.recover || m.detachedMutation != "" || m.notice != "database is locked" {
		t.Fatalf("the retry: recover %t detached %q notice %q", m.reads.recover, m.detachedMutation, m.notice)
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
