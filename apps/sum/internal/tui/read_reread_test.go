package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 15's second finding, review 16's second, third
// and fourth, and their neighbors: while the operator's latest choice of
// results is a saved view, every snapshot that applies leaves the view's
// rows, and the client reads the view once more, whose answer applies in
// full: rows, truncation, name, filter and revision, with the selection
// reconciled. Main replaces the view with the snapshot's results instead.

// viewHost is a host at sequence n with summary 1 and notes 2 to n.
func viewHost(n int64) *storeHost {
	h := &storeHost{sequence: n, next: n, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, views: openable()}
	for id := n; id >= 1; id-- {
		kind := map[bool]string{true: "summary", false: "note"}[id == 1]
		h.results = append(h.results, store.Result{ID: id, Kind: kind, Content: fmt.Sprint("result ", id)})
	}
	return h
}

// add adds a result of kind at the next sequence.
func add(h *storeHost, kind string) {
	h.sequence++
	h.next = h.sequence
	h.results = append([]store.Result{{ID: h.sequence, Kind: kind, Content: fmt.Sprint("result ", h.sequence)}}, h.results...)
}

// viewRun is a client whose snapshot waits behind the list opening
// Connections, with the summaries view opened meanwhile.
type viewRun struct {
	*driven
	list response
}

// startViewRun holds the list opening Connections, adds a result of kind
// the client has not polled, makes a snapshot wait (the poll's when
// polled, otherwise opening Thread's), and opens the summaries view.
func startViewRun(t *testing.T, h *storeHost, kind string, polled bool) *viewRun {
	t.Helper()
	r := &viewRun{driven: drivenClient(t, h)}
	sent := r.run(r.m.gotoSurface("Connections"))
	r.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
	r.list = sentRequest(t, sent, "list-connections")
	add(h, kind)
	waits := map[bool]func() []response{
		true:  func() []response { return r.deliver(h.poll(r.m)) },
		false: func() []response { return r.run(r.m.gotoSurface("Thread")) },
	}[polled]
	if sent := waits(); len(sent) != 0 || !r.m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the snapshot did not wait (sent %d, reads %+v)", len(sent), r.m.reads)
	}
	r.open("summaries")
	return r
}

// open types /view-open name and applies the host's answer.
func (r *viewRun) open(name string) {
	r.t.Helper()
	typed, cmd := typeCommand(r.t, r.m, "/view-open "+name)
	r.answerAll(r.deliver(r.h.answer(sentRequest(r.t, r.run(typed, cmd), "open-view"), name)))
	if want := ids(r.h.viewed(name)); want != ids(r.m.results) || r.m.view == nil || r.m.view.Name != name {
		r.t.Fatalf("setup: the %s view shows %s, want %s", name, ids(r.m.results), want)
	}
}

// release answers the list, so the snapshot is sent, and then the
// snapshot, read now, and returns what the client sends in reply.
func (r *viewRun) release() []response {
	r.t.Helper()
	waited := sentRequest(r.t, r.deliver(r.h.answer(r.list, "")), "snapshot")
	return r.deliver(r.h.answer(waited, ""))
}

// rereads are the saved views read again among sent.
func rereads(sent []response) []response {
	return slices.DeleteFunc(slices.Clone(sent), func(req response) bool { return req.command != "open-view" })
}

func ids(results []store.Result) string {
	sorted := slices.Sorted(slices.Values(resultIDs(results)))
	return fmt.Sprint(sorted)
}

// shows checks that the client shows rows, selects selected, and says
// nothing of a truncated projection.
func (r *viewRun) shows(when, rows string, selected int64) {
	r.t.Helper()
	if ids(r.m.results) != rows || r.m.selectedResultID != selected || r.m.resultsTruncated || strings.Contains(r.m.View().Content, "explicitly truncated") {
		r.t.Fatalf("%s: results %s selected %d truncated %t; want %s selected %d untruncated", when, ids(r.m.results), r.m.selectedResultID, r.m.resultsTruncated, rows, selected)
	}
}

// thread is what Thread shows.
func (r *viewRun) thread() string {
	m := r.m
	m.surface = "Thread"
	return m.View().Content
}

// answerViews answers sent, which must be one read of the view the results
// show, and returns how many views the client read again in reply.
func (r *viewRun) answerViews(sent []response) int {
	r.t.Helper()
	count := 0
	for range 8 {
		reread := rereads(sent)
		if len(reread) == 0 {
			return count
		}
		if len(reread) != 1 || len(sent) != 1 || !reread[0].reread {
			r.t.Fatalf("the client sent %d requests, %d views read again", len(sent), len(reread))
		}
		count++
		sent = r.deliver(r.h.answer(reread[0], r.m.resultsView.name))
	}
	r.t.Fatal("the client kept reading the view")
	return count
}

// Review 15 finding P2 2, the reviewer's schedule with the store's limits:
// with only the list opening Connections slow, the operator opens the
// summaries view while Thread's snapshot waits, after a note the client has
// not polled for. The snapshot leaves the view's rows on screen, selection
// and all, and the client reads the view once again; its answer shows the
// view, untruncated. Thread, opened before the view is read again, shows the
// view's rows under its name. Neighbors: the same without a truncated
// projection, where a selection still in the view stays; and a view known
// to be as new, because the client had polled for the note before it
// opened, which is read again all the same, at the cost of one read.
func TestASnapshotLeavesASavedViewAndReadsItAgain(t *testing.T) {
	for _, c := range []struct {
		name     string
		n        int64
		kind     string
		polled   bool
		selected int64
		final    string
	}{
		{name: "TruncatedProjection", n: 100, kind: "note", selected: 1, final: "[1]"},
		{name: "Untruncated", n: 2, kind: "note", selected: 1, final: "[1]"},
		{name: "UntruncatedSelectionKept", n: 2, kind: "summary", selected: 3, final: "[1 3]"},
		{name: "KnownToBeAsNew", n: 2, kind: "note", polled: true, selected: 1, final: "[1]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := viewHost(c.n)
			r := startViewRun(t, h, c.kind, c.polled)
			r.m.selectedResultID = c.selected
			before := ids(r.m.results)
			sent := r.release()
			if r.m.sequence != h.sequence {
				t.Fatalf("the snapshot that waited did not apply: sequence %d, want %d", r.m.sequence, h.sequence)
			}
			r.shows("after the snapshot that waited", before, c.selected)
			if thread := r.thread(); !strings.Contains(thread, "View summaries (revision 1)") || !strings.Contains(thread, "Result 1 · summary") || strings.Contains(thread, "· note ·") || strings.Contains(thread, "Result 2 ·") {
				t.Fatalf("Thread shows the snapshot's results under the view's name:\n%s", thread)
			}
			reread := rereads(sent)
			if len(reread) != 1 || len(sent) != 1 || !reread[0].reread || reread[0].operator || reread[0].interactive || reread[0].history != r.m.history || reread[0].known != h.sequence {
				t.Fatalf("the client sent %d requests, %d views read again: %+v", len(sent), len(reread), reread)
			}
			r.m.notice = "earlier notice"
			if r.answerViews(sent); r.m.notice != "earlier notice" || r.m.view == nil || r.m.view.Name != "summaries" {
				t.Fatalf("the view read again changed the notice to %q or the view", r.m.notice)
			}
			r.shows("after the view was read again", c.final, c.selected)
			if snapshots := r.cursorPolls(4); snapshots != 0 {
				t.Fatalf("after the polls: %d snapshots", snapshots)
			}
			r.shows("after the polls", c.final, c.selected)
		})
	}
}

// Review 16 finding P2 2, both placements of the reviewer's redundant poll,
// with one summary and notes 2 to 100, note 101 not polled for, and the
// summaries view opened while Thread's snapshot waits: a poll just before
// the list is answered learns of note 101, and its snapshot joins the one
// waiting; a poll just after the list releases the waited snapshot asks
// for a second, at the same position. Either way every snapshot that
// applies leaves the view's rows, each is followed by one read of the view,
// and the client ends showing summary 1 alone, selected and untruncated,
// after four quiet polls, as main does when its snapshot answered first.
func TestARedundantPollLeavesTheSavedView(t *testing.T) {
	for _, c := range []struct {
		name      string
		snapshots int
	}{
		{"BeforeTheList", 1},
		{"BeforeTheSnapshotsAnswer", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := viewHost(100)
			r := startViewRun(t, h, "note", false)
			r.m.selectedResultID = 1
			var sent []response
			if c.name == "BeforeTheList" {
				if polled := r.deliver(h.poll(r.m)); len(polled) != 0 || r.m.known != 101 {
					t.Fatalf("setup: the poll sent %d requests, known %d", len(polled), r.m.known)
				}
				sent = r.release()
			} else {
				waited := sentRequest(t, r.deliver(h.answer(r.list, "")), "snapshot")
				if polled := r.deliver(h.poll(r.m)); len(polled) != 0 || !r.m.reads.wanted[readSnapshot] {
					t.Fatalf("setup: the poll's snapshot did not wait (sent %d)", len(polled))
				}
				sent = r.deliver(h.answer(waited, ""))
			}
			r.shows("after the first snapshot", "[1]", 1)
			replies := r.answerAllAndCollect(sent)
			if views := len(rereads(sent)) + len(rereads(replies)); views != c.snapshots {
				t.Fatalf("%d views read again for %d snapshots", views, c.snapshots)
			}
			r.shows("after the views were read again", "[1]", 1)
			if snapshots := r.cursorPolls(4); snapshots != 0 {
				t.Fatalf("after the polls: %d snapshots", snapshots)
			}
			r.shows("after the polls", "[1]", 1)
		})
	}
}

// Review 16 finding P2 3: the client's read of the view again, alone,
// cannot reach the host, which shows the error and the host lost, rows
// kept. Reachability is back by the next poll, whose recovery snapshot
// leaves the view's rows as any snapshot does, and the view is read once
// more, so the operator keeps summary 1 alone, selected, with 100 notes or
// with 3 results.
func TestARecoverySnapshotAfterAFailedViewReadKeepsTheView(t *testing.T) {
	for _, n := range []int64{100, 2} {
		t.Run(fmt.Sprint(n+1, "Results"), func(t *testing.T) {
			h := viewHost(n)
			r := startViewRun(t, h, "note", false)
			r.m.selectedResultID = 1
			reread := rereads(r.release())
			lost := h.answer(reread[0], "summaries")
			lost.err, lost.value = errors.New("connection refused"), protocol.Response{}
			if sent := r.deliver(lost); len(sent) != 0 || r.m.notice != "connection refused" || r.m.connected {
				t.Fatalf("the lost read again: notice %q connected %t, %d sent", r.m.notice, r.m.connected, len(sent))
			}
			r.shows("after the lost read again", "[1]", 1)
			sent := r.deliver(h.poll(r.m))
			if len(sent) != 1 || sent[0].command != "snapshot" {
				t.Fatalf("the poll that found the host sent %d requests", len(sent))
			}
			replies := r.answerAllAndCollect(sent)
			if views := rereads(replies); len(views) != 1 {
				t.Fatalf("the recovery snapshot read the view again %d times", len(views))
			}
			r.shows("after the recovery snapshot", "[1]", 1)
			if snapshots := r.cursorPolls(4); snapshots != 0 {
				t.Fatalf("after the polls: %d snapshots", snapshots)
			}
			r.shows("after the polls", "[1]", 1)
		})
	}
}

// Review 16 finding P2 4: the operator opens the summaries view at
// revision 1, filtering summaries, while Thread's snapshot waits; another
// writer saves revision 2 of it, filtering notes, at sequence 3 before the
// view's answer arrives. The snapshot at 3 leaves the view's rows, and the
// view read again answers revision 2, which applies in full: Thread shows
// note 2 under revision 2, and the selection moves to it.
func TestAViewReadAgainShowsTheRevisionItReads(t *testing.T) {
	h := viewHost(2)
	r := &viewRun{driven: drivenClient(t, h)}
	sent := r.run(r.m.gotoSurface("Connections"))
	r.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
	r.list = sentRequest(t, sent, "list-connections")
	if sent := r.run(r.m.gotoSurface("Thread")); len(sent) != 0 || !r.m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the snapshot did not wait (sent %d)", len(sent))
	}
	typed, cmd := typeCommand(t, r.m, "/view-open summaries")
	opened := h.answer(sentRequest(t, r.run(typed, cmd), "open-view"), "summaries")
	h.sequence, h.next = 3, 3
	h.views = slices.Clone(h.views)
	h.views[slices.IndexFunc(h.views, func(view store.View) bool { return view.Name == "summaries" })] = store.View{Name: "summaries", KindFilter: "note", Revision: 2}
	r.answerAll(r.deliver(opened))
	if ids(r.m.results) != "[1]" || r.m.view.Revision != 1 {
		t.Fatalf("setup: the view shows %s at revision %d", ids(r.m.results), r.m.view.Revision)
	}
	r.answerAll(r.release())
	thread := r.thread()
	if ids(r.m.results) != "[2]" || r.m.view.Revision != 2 || r.m.view.KindFilter != "note" || r.m.selectedResultID != 2 || !strings.Contains(thread, "View summaries (revision 2)") || !strings.Contains(thread, "Result 2 · note") || strings.Contains(thread, "Result 1 ·") {
		t.Fatalf("the view read again: results %s view %+v selected %d\n%s", ids(r.m.results), r.m.view, r.m.selectedResultID, thread)
	}
	if snapshots := r.cursorPolls(4); snapshots != 0 || ids(r.m.results) != "[2]" || r.m.view.Revision != 2 {
		t.Fatalf("after the polls: %d snapshots, results %s revision %d", snapshots, ids(r.m.results), r.m.view.Revision)
	}
}

// The view read again is bounded, and ends when the operator leaves the
// view:
//
//   - a rejected read shows its error, keeps the rows, and is not sent again
//     on quiet polls, only after the next snapshot that applies;
//   - at most one is in flight: snapshots that apply meanwhile send exactly
//     one more once it answers;
//   - a second snapshot at the same position reads it again too;
//   - the Results list opened before the answer ends the view: the answer
//     replaces nothing and later snapshots replace the results with theirs,
//     reading nothing;
//   - another view opened is the one read again;
//   - a view inspected meanwhile stays shown in Thread's header while the
//     view read again updates the rows;
//   - a view the store no longer has, here after a replacement only the
//     snapshot reveals, is reported, and the snapshot's results show.
func TestAViewReadAgainIsBounded(t *testing.T) {
	t.Run("RejectedUntilTheNextSnapshot", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		rejected := h.answer(reread[0], "summaries")
		rejected.err, rejected.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
		if sent := r.deliver(rejected); len(sent) != 0 || r.m.notice != "database is locked" || ids(r.m.results) != "[1]" || !r.m.connected {
			t.Fatalf("the rejected read again: notice %q results %s, %d sent", r.m.notice, ids(r.m.results), len(sent))
		}
		for range 4 {
			sent := r.deliver(h.poll(r.m))
			if len(rereads(sent)) != 0 {
				t.Fatal("a quiet poll read the view again")
			}
			r.answerAll(sent)
		}
		add(h, "summary")
		if r.answerAll(r.deliver(h.poll(r.m))); ids(r.m.results) != "[1 4]" {
			t.Fatalf("the next snapshot did not read the view again: results %s", ids(r.m.results))
		}
	})
	// Seed 16531 of 115 events: a read again that cannot reach the host
	// loses it and stays wanted, since the rows are behind the snapshot
	// that applied. Nothing reads it while the host stays unreachable, and
	// the first answer that reaches the host, here opening Tasks, sends it;
	// no snapshot follows, since that answer showed the host reached.
	t.Run("LostUntilAnAnswerReachesTheHost", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		add(h, "summary")
		reread := rereads(r.release())
		lost := h.answer(reread[0], "summaries")
		lost.err, lost.value = errors.New("connection refused"), protocol.Response{}
		if sent := r.deliver(lost); len(sent) != 0 || r.m.connected || !r.m.resultsView.wanted || ids(r.m.results) != "[1]" {
			t.Fatalf("the lost read again: connected %t, view %+v, results %s, %d sent", r.m.connected, r.m.resultsView, ids(r.m.results), len(sent))
		}
		for range 3 {
			typed, cmd := r.m.gotoSurface("Memory")
			for _, req := range r.run(typed, cmd) {
				failed := h.answer(req, "")
				failed.err, failed.value = errors.New("connection refused"), protocol.Response{}
				if sent := r.deliver(failed); len(rereads(sent)) != 0 {
					t.Fatal("an answer that did not reach the host read the view again")
				}
			}
		}
		sent := r.run(r.m.gotoSurface("Tasks"))
		replies := r.answerAllAndCollect(sent)
		if len(rereads(replies)) != 1 || ids(r.m.results) != "[1 4]" || r.m.resultsView.wanted || r.m.resultsView.reading {
			t.Fatalf("after the host answered: %d reads again, results %s, view %+v", len(rereads(replies)), ids(r.m.results), r.m.resultsView)
		}
		if r.cursorPolls(4) != 0 || ids(r.m.results) != "[1 4]" {
			t.Fatalf("after the polls: results %s", ids(r.m.results))
		}
	})
	t.Run("OneReadInFlight", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		for range 2 {
			add(h, "summary")
			if replies := r.answerAllAndCollect(r.deliver(h.poll(r.m))); len(rereads(replies)) != 0 || !r.m.resultsView.wanted || !r.m.resultsView.reading {
				t.Fatalf("a snapshot applied with a read in flight read the view again (%d, view %+v)", len(rereads(replies)), r.m.resultsView)
			}
		}
		if views := r.answerViews(r.deliver(h.answer(reread[0], "summaries"))); views != 1 || ids(r.m.results) != "[1 4 5]" {
			t.Fatalf("after the read in flight answered: %d more, results %s", views, ids(r.m.results))
		}
		if r.cursorPolls(4) != 0 || ids(r.m.results) != "[1 4 5]" {
			t.Fatalf("after the polls: results %s", ids(r.m.results))
		}
	})
	t.Run("SecondSnapshotAtTheSamePosition", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		r.answerViews(r.release())
		// Refreshing on Results reads the Results list, which leaves the
		// view, as on main; Thread reads only the snapshot.
		sequence := r.m.sequence
		r.m.surface = "Thread"
		sent := r.deliver(ctrlKey('r'))
		replies := r.answerAllAndCollect(sent)
		snapshots := slices.DeleteFunc(append(sent, replies...), func(req response) bool { return req.command != "snapshot" })
		if r.m.sequence != sequence || len(snapshots) == 0 || len(rereads(replies)) != len(snapshots) || ids(r.m.results) != "[1]" {
			t.Fatalf("the refresh at %d: %d views read again for %d snapshots, results %s", r.m.sequence, len(rereads(replies)), len(snapshots), ids(r.m.results))
		}
	})
	t.Run("ResultsOpenedBeforeTheAnswer", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		r.answerAll(r.run(r.m.gotoSurface("Results")))
		r.answerAll(reread)
		if ids(r.m.results) != "[1 2 3]" || r.m.resultsView.name != "" {
			t.Fatalf("the late view read again replaced the Results list: %s", ids(r.m.results))
		}
		add(h, "summary")
		if replies := r.answerAllAndCollect(r.deliver(h.poll(r.m))); len(rereads(replies)) != 0 || ids(r.m.results) != "[1 2 3 4]" {
			t.Fatalf("the next snapshot: %d views read again, results %s", len(rereads(replies)), ids(r.m.results))
		}
	})
	t.Run("AnotherViewOpened", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		r.open("notes")
		reread := rereads(r.release())
		if len(reread) != 1 || ids(r.m.results) != "[2 3]" || r.m.view.Name != "notes" {
			t.Fatalf("after the snapshot: %d views read again, results %s", len(reread), ids(r.m.results))
		}
		r.answerViews(reread)
		if ids(r.m.results) != "[2 3]" || r.m.view.Name != "notes" || r.cursorPolls(4) != 0 {
			t.Fatalf("after the notes view was read again: results %s view %s", ids(r.m.results), r.m.view.Name)
		}
	})
	t.Run("AnotherViewInspected", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		inspected := &store.View{Name: "notes", KindFilter: "note"}
		r.deliver(response{command: "inspect-view", history: r.m.history, known: r.m.known, value: protocol.Response{View: inspected}})
		add(h, "summary")
		reread := rereads(r.release())
		if len(reread) != 1 || ids(r.m.results) != "[1]" {
			t.Fatalf("after the snapshot: %d views read again, results %s", len(reread), ids(r.m.results))
		}
		r.answerViews(reread)
		if ids(r.m.results) != "[1 4]" || r.m.view != inspected {
			t.Fatalf("after the view was read again: results %s view %+v", ids(r.m.results), r.m.view)
		}
	})
	t.Run("NoLongerSaved", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		// The store is replaced at 1, below what the client knew when the
		// waited snapshot was sent, without the summaries view.
		h.replace(1, false)
		h.results, h.views = []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}, []store.View{{Name: "notes", KindFilter: "note", Revision: 1}}
		sent := r.release()
		if len(rereads(sent)) != 0 || ids(r.m.results) != "[1]" || r.m.results[0].Kind != "note" || r.m.resultsView.name != "" || r.m.view != nil || !strings.Contains(r.m.notice, "View summaries is no longer saved") || r.m.sequence != 1 || r.m.history != 1 {
			t.Fatalf("the snapshot without the view: %d views read again, results %+v view %+v notice %q sequence %d history %d", len(rereads(sent)), r.m.results, r.m.view, r.m.notice, r.m.sequence, r.m.history)
		}
		if r.answerAll(sent); r.cursorPolls(4) != 0 || ids(r.m.results) != "[1]" {
			t.Fatalf("after the polls: results %s", ids(r.m.results))
		}
	})
}

// answerAllAndCollect answers each request in sent, read when delivered,
// and returns every request sent in reply.
func (d *driven) answerAllAndCollect(sent []response) []response {
	var all []response
	for range 64 {
		if len(sent) == 0 {
			return all
		}
		subject := map[bool]string{true: d.m.resultsView.name}[sent[0].reread]
		reply := d.deliver(d.h.answer(sent[0], subject))
		all = append(all, reply...)
		sent = append(sent[1:], reply...)
	}
	d.t.Fatal("the client kept sending requests")
	return all
}
