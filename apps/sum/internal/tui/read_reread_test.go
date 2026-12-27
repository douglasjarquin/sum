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
// and fourth, review 17's five, and their neighbors: while the operator's
// latest choice of results is a saved view, every snapshot that applies
// leaves the view's rows, and the client reads the view once more, whose
// answer applies in full: rows, untruncated, and the view they were read
// from, its revision and filter, which head them, with the selection
// reconciled. Main replaces the view with the snapshot's results instead.
// The choice is the operator's act; the client's own read of the view
// never touches connectivity, and a failed one marks the rows as last read.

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
		if len(reread) != 1 || len(sent) != 1 || !reread[0].own {
			r.t.Fatalf("the client sent %d requests, %d views read again", len(sent), len(reread))
		}
		count++
		sent = r.deliver(r.h.answer(reread[0], r.m.choice.name))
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
	t.Parallel()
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
			if len(reread) != 1 || len(sent) != 1 || !reread[0].own || reread[0].operator || reread[0].interactive || reread[0].history != r.m.history || reread[0].known != h.sequence {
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

// failViews answers sent and every request sent in reply, read when
// delivered, with failure in place of the answer to each of the client's
// own reads of the view, and counts the snapshots and those reads.
func (r *viewRun) failViews(sent []response, failure error) (snapshots, views int) {
	r.t.Helper()
	for range 64 {
		if len(sent) == 0 {
			return snapshots, views
		}
		req := sent[0]
		answer := r.h.answer(req, map[bool]string{true: r.m.choice.name}[req.own])
		switch {
		case req.own:
			views++
			answer.err, answer.value = failure, protocol.Response{}
		case req.command == "snapshot":
			snapshots++
		}
		sent = append(sent[1:], r.deliver(answer)...)
	}
	r.t.Fatal("the client kept sending requests")
	return snapshots, views
}

// marked reports whether both surfaces show the marker of a failed read of
// the view, whole, at 80 columns.
func (r *viewRun) marked() bool {
	m := r.m
	m.width = 80
	for _, surface := range []string{"Thread", "Results"} {
		m.surface = surface
		if !strings.Contains(m.View().Content, staleView) {
			return false
		}
	}
	return true
}

// Review 17 finding P2 3, the reviewer's selective failure: only the
// client's own read of the view fails, each time it is sent, timed out or
// rejected, while every poll and every other read succeeds. The failure
// marks the rows on both surfaces and does nothing else: the host stays
// connected, no poll takes a recovery snapshot, the notice stays, and no
// read of the view follows through twelve polls; main is connected after
// its one snapshot too. The next snapshot that applies reads the view
// again, whose success clears the marker.
func TestAFailedViewReadOnlyMarksTheRows(t *testing.T) {
	for _, failure := range []error{errors.New("context deadline exceeded"), &protocol.Rejection{Message: "database is locked"}} {
		t.Run(map[bool]string{true: "Rejected", false: "TimedOut"}[rejectionOf(failure) != nil], func(t *testing.T) {
			h := viewHost(2)
			r := &viewRun{driven: drivenClient(t, h)}
			r.open("summaries")
			add(h, "summary")
			snapshots, views := r.failViews(r.deliver(h.poll(r.m)), failure)
			r.m.notice = "earlier notice"
			for range 12 {
				more, again := r.failViews(r.deliver(h.poll(r.m)), failure)
				snapshots, views = snapshots+more, views+again
			}
			if !r.m.connected || r.m.disconnectSeen || snapshots != 1 || views != 1 || r.m.notice != "earlier notice" || len(r.m.reads.dropped) != 0 {
				t.Fatalf("after twelve polls: connected %t, %d snapshots, %d views read, notice %q, dropped %v", r.m.connected, snapshots, views, r.m.notice, r.m.reads.dropped)
			}
			r.shows("after the failed reads", "[1]", 1)
			if !r.m.choice.stale || !r.marked() || r.m.choice.name != "summaries" {
				t.Fatalf("the failed read is not marked on both surfaces (choice %+v)\n%s", r.m.choice, r.m.View().Content)
			}
			add(h, "summary")
			if r.answerAll(r.deliver(h.poll(r.m))); r.m.choice.stale || strings.Contains(r.m.View().Content, staleView) || ids(r.m.results) != "[1 3 4]" {
				t.Fatalf("the next snapshot's read did not clear the marker: results %s, choice %+v", ids(r.m.results), r.m.choice)
			}
		})
	}
}

// The marker of a failed read of the view ends when the operator chooses
// other results, at the act, before any answer: opening Results, whose
// list is then refused over the limit, or opening the notes view, whose
// answer then shows the notes.
func TestChoosingOtherResultsClearsTheMarker(t *testing.T) {
	for _, leave := range []string{"Results", "notes"} {
		t.Run(leave, func(t *testing.T) {
			h := viewHost(101)
			r := &viewRun{driven: drivenClient(t, h)}
			r.open("summaries")
			add(h, "summary")
			r.failViews(r.deliver(h.poll(r.m)), &protocol.Rejection{Message: "database is locked"})
			if !r.marked() {
				t.Fatalf("setup: the failed read is not marked (choice %+v)", r.m.choice)
			}
			var sent []response
			if leave == "Results" {
				sent = r.run(r.m.gotoSurface("Results"))
			} else {
				typed, cmd := typeCommand(t, r.m, "/view-open notes")
				sent = r.run(typed, cmd)
			}
			if r.m.choice.stale || strings.Contains(r.m.View().Content, staleView) {
				t.Fatalf("choosing %s left the marker (choice %+v)", leave, r.m.choice)
			}
			r.answerAll(sent)
			if r.cursorPolls(4); r.m.choice.stale || strings.Contains(r.m.View().Content, staleView) {
				t.Fatalf("after the answer to choosing %s: choice %+v", leave, r.m.choice)
			}
		})
	}
}

// Review 17 finding P2 3's second schedule: the client's own read of the
// view is held while the operator opens Results, whose list succeeds,
// holds the Connections list, and types /connection-grants cn_a; then the
// obsolete read fails. Nothing is dropped and the host stays connected:
// the typed grant read is sent behind the list and answered, and the
// dropped-reads row never appears.
func TestAnObsoleteFailedViewReadDropsNothing(t *testing.T) {
	h := viewHost(2)
	r := startViewRun(t, h, "note", false)
	held := rereads(r.release())
	r.answerAll(r.run(r.m.gotoSurface("Results")))
	sent := r.run(r.m.gotoSurface("Connections"))
	r.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
	list := sentRequest(t, sent, "list-connections")
	typed, cmd := typeCommand(t, r.m, "/connection-grants cn_a")
	if sent := r.run(typed, cmd); len(sent) != 0 || !r.m.reads.wanted[readGrants] {
		t.Fatalf("setup: the typed grant read did not wait (sent %d, reads %+v)", len(sent), r.m.reads)
	}
	failed := h.answer(held[0], "summaries")
	failed.err, failed.value = errors.New("context deadline exceeded"), protocol.Response{}
	if sent := r.deliver(failed); len(sent) != 0 || !r.m.connected || !r.m.reads.wanted[readGrants] || len(r.m.reads.dropped) != 0 || r.m.choice.stale {
		t.Fatalf("the obsolete failed read: %d sent, connected %t, reads %+v, choice %+v", len(sent), r.m.connected, r.m.reads, r.m.choice)
	}
	r.answerAll(r.deliver(h.answer(list, "")))
	if r.cursorPolls(4); !r.m.connected || len(r.m.reads.dropped) != 0 || r.m.reads.droppedRow(80) != "" || r.m.grantsFor != "cn_a" {
		t.Fatalf("after the polls: connected %t, dropped %v, grants for %q", r.m.connected, r.m.reads.dropped, r.m.grantsFor)
	}
}

// Review 16 finding P2 4, kept: the operator opens the summaries view at
// revision 1, filtering summaries, while Thread's snapshot waits; another
// writer saves revision 2 of it, filtering notes, at sequence 3 before the
// view's answer arrives. The snapshot at 3 leaves the view's rows, and the
// view read again answers revision 2, which applies in full: both surfaces
// head note 2 with revision 2 and its filter, and the selection moves to
// it. The view the operator opened stays the one inspected, at revision 1.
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
	if ids(r.m.results) != "[1]" || r.m.resultsFrom.Revision != 1 {
		t.Fatalf("setup: the view shows %s at revision %d", ids(r.m.results), r.m.resultsFrom.Revision)
	}
	r.answerAll(r.release())
	heading := "View summaries (revision 2) · filter note"
	thread := r.thread()
	if ids(r.m.results) != "[2]" || r.m.resultsFrom.Revision != 2 || r.m.resultsFrom.KindFilter != "note" || r.m.selectedResultID != 2 || !strings.Contains(thread, heading+"\nResult 2 · note") || strings.Contains(thread, "Result 1 ·") || !strings.Contains(r.m.View().Content, heading) {
		t.Fatalf("the view read again: results %s from %+v selected %d\n%s", ids(r.m.results), r.m.resultsFrom, r.m.selectedResultID, thread)
	}
	if r.m.view.Revision != 1 {
		t.Fatalf("the view read again changed the view inspected to revision %d", r.m.view.Revision)
	}
	if snapshots := r.cursorPolls(4); snapshots != 0 || ids(r.m.results) != "[2]" || r.m.resultsFrom.Revision != 2 {
		t.Fatalf("after the polls: %d snapshots, results %s from %+v", snapshots, ids(r.m.results), r.m.resultsFrom)
	}
}

// inspected delivers the host's answer to the operator's /view-inspect, or
// /view-evaluate, of view name.
func (r *viewRun) inspected(command, name string) {
	r.t.Helper()
	typed, cmd := typeCommand(r.t, r.m, "/"+command+" "+name)
	req := sentRequest(r.t, r.run(typed, cmd), map[string]string{"view-inspect": "inspect-view", "view-evaluate": "evaluate-view"}[command])
	view, _ := r.h.saved(name)
	req.err, req.value = nil, protocol.Response{View: &view}
	if command == "view-evaluate" {
		req.value = protocol.Response{ViewEvaluation: &store.ViewEvaluation{View: view}}
	}
	r.answerAll(r.deliver(req))
	if r.m.view == nil || r.m.view.Name != name {
		r.t.Fatalf("setup: the %s of %s left the view inspected %+v", command, name, r.m.view)
	}
}

// heads checks that both surfaces head the results with view name at its
// revision and filter, Thread with the results whose lines start with rows
// right after it, or with no view when name is empty, and that no other
// view heads them.
func (r *viewRun) heads(when, name string, rows ...string) {
	r.t.Helper()
	m := r.m
	for _, surface := range []string{"Thread", "Results"} {
		m.surface = surface
		content := m.View().Content
		if surface == "Results" {
			content = strings.Join(m.renderResults(m.width), "\n")
		}
		heading := ""
		if name != "" {
			view, _ := r.h.saved(name)
			heading = fmt.Sprintf("View %s (revision %d) · filter %s", name, view.Revision, view.KindFilter)
		}
		for _, other := range []string{"summaries", "notes"} {
			if other != name && strings.Contains(content, "View "+other+" (revision") {
				r.t.Fatalf("%s: %s heads the results with the %s view\n%s", when, surface, other, content)
			}
		}
		switch {
		case name == "":
			if surface == "Thread" && strings.Contains(content, "Result ") {
				r.t.Fatalf("%s: Thread shows results with no saved view\n%s", when, content)
			}
		case surface == "Thread":
			lines := strings.Split(content, "\n")
			at := slices.Index(lines, heading)
			var shown []string
			for _, line := range lines[at+1:] {
				if at < 0 || !strings.HasPrefix(line, "Result ") && len(shown) > 0 && !strings.HasPrefix(line, "result ") {
					break
				}
				if strings.HasPrefix(line, "Result ") {
					shown = append(shown, line)
				}
			}
			if at < 0 || len(shown) != len(rows) || slices.ContainsFunc(rows, func(row string) bool {
				return !slices.ContainsFunc(shown, func(line string) bool { return strings.HasPrefix(line, row) })
			}) {
				r.t.Fatalf("%s: Thread does not show %q under %q\n%s", when, rows, heading, content)
			}
		case !strings.Contains(content, "Results · Enter inspect · e export\n"+heading):
			r.t.Fatalf("%s: Results is not headed %q\n%s", when, heading, content)
		}
	}
}

// Review 17 finding P2 1: the heading of the results names the view their
// rows were read from, whatever view the operator inspects or evaluates.
//
//   - The reviewer's schedule: summary 1 and notes 2 to 101, the summaries
//     view opened, the notes view inspected, note 102 added, five cursor
//     polls: summary 1 stays, under the summaries view on both surfaces,
//     while the notes view stays the one inspected.
//   - Its small neighbor, summary 4 added and four quiet polls: Result 4
//     shows under the summaries view, never the notes view.
//   - The notes view inspected while the summaries view's read is in
//     flight, and evaluated after it answers.
//   - Results opened from the view: its list shows under no view, on
//     Results and back on Thread, which shows no results.
func TestTheResultsHeadingNamesTheViewTheRowsCameFrom(t *testing.T) {
	t.Run("InspectedOnThread", func(t *testing.T) {
		h := viewHost(101)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		r.m.surface = "Thread"
		r.inspected("view-inspect", "notes")
		add(h, "note")
		r.cursorPolls(5)
		r.heads("after five polls", "summaries", "Result 1 · summary")
		if ids(r.m.results) != "[1]" || r.m.resultsFrom.Name != "summaries" || r.m.view.Name != "notes" || r.m.resultsTruncated {
			t.Fatalf("after five polls: results %s from %+v, inspected %+v", ids(r.m.results), r.m.resultsFrom, r.m.view)
		}
	})
	t.Run("InspectedThenQuietPolls", func(t *testing.T) {
		h := viewHost(2)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		r.inspected("view-inspect", "notes")
		add(h, "summary")
		r.cursorPolls(4)
		r.heads("after four polls", "summaries", "Result 1 · summary", "Result 3 · summary")
	})
	t.Run("InspectedWhileAReadIsInFlight", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "summary", false)
		held := rereads(r.release())
		r.inspected("view-inspect", "notes")
		r.heads("with the read in flight", "summaries", "Result 1 · summary", "Result 3 · summary")
		add(h, "summary")
		r.answerAll(r.deliver(h.answer(held[0], "summaries")))
		r.inspected("view-evaluate", "notes")
		r.heads("after the read and an evaluation", "summaries", "Result 1 · summary", "Result 3 · summary", "Result 4 · summary")
		if r.m.view.Name != "notes" || r.m.viewEvaluation == nil {
			t.Fatalf("the evaluation is not the view inspected: %+v", r.m.view)
		}
	})
	t.Run("ResultsOpenedThenThread", func(t *testing.T) {
		h := viewHost(2)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		r.answerAll(r.run(r.m.gotoSurface("Results")))
		r.answerAll(r.run(r.m.gotoSurface("Thread")))
		r.heads("back on Thread", "")
		if ids(r.m.results) != "[1 2]" || r.m.resultsFrom != nil || r.m.view.Name != "summaries" {
			t.Fatalf("after Results: results %s from %+v, inspected %+v", ids(r.m.results), r.m.resultsFrom, r.m.view)
		}
	})
}

// Review 17 finding P2 2: opening Results is the operator leaving the view,
// whatever the host answers. With summary 1 and notes 2 to 101, the Results
// list is refused over the 100-result limit; with three results, over the
// byte limit; or it cannot reach the host. Then note 102, or 4, is added
// and five cursor polls are taken: the snapshot shows its newest results,
// truncated over 100 with the newest selected, under no view, and nothing
// reads the view again. Neighbors: the client's own read of the view held
// across the refused list, and the operator's /view-open of notes held
// across a Results list that succeeds, both answered late, change nothing.
func TestOpeningResultsLeavesTheView(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		n       int64
		failure error
	}{
		{"OverTheResultLimit", 101, nil},
		{"OverTheByteLimit", 3, &protocol.Rejection{Message: "result projection exceeds 2 MiB; narrow it with a view"}},
		{"ListLost", 3, errors.New("connection refused")},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := viewHost(c.n)
			r := &viewRun{driven: drivenClient(t, h)}
			r.open("summaries")
			r.m.selectedResultID = 1
			list := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
			answer := h.answer(list, "")
			if c.failure != nil {
				answer.err, answer.value = c.failure, protocol.Response{}
			}
			if answer.err == nil {
				t.Fatalf("setup: the Results list was not refused")
			}
			r.deliver(answer)
			if r.m.choice.name != "" || r.m.resultsFrom == nil || ids(r.m.results) != "[1]" {
				t.Fatalf("the refused list: choice %+v, results %s from %+v", r.m.choice, ids(r.m.results), r.m.resultsFrom)
			}
			r.heads("after the refused list", "summaries", "Result 1 · summary")
			add(h, "note")
			views := 0
			for range 5 {
				replies := r.answerAllAndCollect(r.deliver(h.poll(r.m)))
				views += len(rereads(replies))
			}
			settled(t, r.m)
			want := sortedResults(h.snapshot().Results)
			// Summary 1 stays selected while the snapshot carries it; past
			// 100 results it does not, and the newest is selected.
			truncated, selected := c.n+1 > 100, int64(1)
			if truncated {
				selected = h.sequence
			}
			if views != 0 || fmt.Sprint(sortedResults(r.m.results)) != fmt.Sprint(want) || r.m.resultsTruncated != truncated || r.m.resultsFrom != nil || r.m.selectedResultID != selected || strings.Contains(strings.Join(r.m.renderResults(100), "\n"), "explicitly truncated") != truncated {
				t.Fatalf("after five polls: %d views read, %d results from %+v, truncated %t, selected %d", views, len(r.m.results), r.m.resultsFrom, r.m.resultsTruncated, r.m.selectedResultID)
			}
			r.heads("after five polls", "")
		})
	}
	t.Run("LateViewReadAfterLeaving", func(t *testing.T) {
		h := viewHost(101)
		r := startViewRun(t, h, "summary", false)
		held := rereads(r.release())
		r.deliver(h.answer(sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results"), ""))
		add(h, "summary")
		if sent := r.deliver(h.answer(held[0], "summaries")); len(sent) != 0 || ids(r.m.results) != "[1 102]" || r.m.choice.name != "" {
			t.Fatalf("the late read of the view: %d sent, results %s, choice %+v", len(sent), ids(r.m.results), r.m.choice)
		}
		add(h, "note")
		r.cursorPolls(5)
		if !r.m.resultsTruncated || r.m.resultsFrom != nil || len(r.m.results) != 100 {
			t.Fatalf("after five polls: %d results from %+v, truncated %t", len(r.m.results), r.m.resultsFrom, r.m.resultsTruncated)
		}
	})
	t.Run("LateOperatorOpenAfterLeaving", func(t *testing.T) {
		h := viewHost(2)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		typed, cmd := typeCommand(t, r.m, "/view-open notes")
		late := h.answer(sentRequest(t, r.run(typed, cmd), "open-view"), "notes")
		r.answerAll(r.run(r.m.gotoSurface("Results")))
		r.answerAll(r.deliver(late))
		r.heads("after the late open", "")
		if ids(r.m.results) != "[1 2]" || r.m.choice.name != "" || r.cursorPolls(4) != 0 || ids(r.m.results) != "[1 2]" {
			t.Fatalf("the late open of the notes view: results %s, choice %+v", ids(r.m.results), r.m.choice)
		}
	})
}

// Reads of one chosen view apply in the order they were sent. A snapshot
// applies, so the client reads the summaries view on its own, and the host
// reads that at once; a summary is added and the operator opens the view
// again, which answers first, with the new summary. The client's own read,
// sent earlier, then answers, succeeding or failing: it changes nothing,
// so the rows keep the new summary, unmarked. (The client's own read never
// goes out while the operator's is unanswered, so only the operator's can
// be the later one.)
func TestAViewReadSentEarlierAndAnsweredLaterChangesNothing(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "Succeeded", true: "Rejected"}[failed], func(t *testing.T) {
			h := viewHost(2)
			r := startViewRun(t, h, "note", false)
			r.answerViews(r.release())
			add(h, "note")
			own := rereads(r.deliver(h.answer(sentRequest(t, r.deliver(h.poll(r.m)), "snapshot"), "")))
			if len(own) != 1 || !own[0].own {
				t.Fatalf("the snapshot sent %d reads of the view", len(own))
			}
			early := h.answer(own[0], "summaries")
			if failed {
				early.err, early.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
			}
			add(h, "summary")
			want := ids(h.viewed("summaries"))
			typed, cmd := typeCommand(t, r.m, "/view-open summaries")
			if sent := r.deliver(h.answer(sentRequest(t, r.run(typed, cmd), "open-view"), "summaries")); len(sent) != 0 || ids(r.m.results) != want {
				t.Fatalf("the operator's open: sent %d, results %s, want %s", len(sent), ids(r.m.results), want)
			}
			r.answerAll(r.deliver(early))
			if ids(r.m.results) != want || r.marked() || r.m.choice.name != "summaries" {
				t.Fatalf("the client's earlier read answered late: results %s, marked %t, choice %+v", ids(r.m.results), r.marked(), r.m.choice)
			}
		})
	}
}

// Review 17 finding P2 4's third schedule: with summary 1 open, summary 3
// is added and its snapshot applies; the view's read is held; a poll fails
// and the next finds the host, whose recovery snapshot is rejected. The
// held read, sent before the loss, then answers: it installs the view's
// rows the host read, summary 3 included, and nothing else, so the notice
// still shows the rejection and four quiet polls change nothing.
func TestAViewReadSentBeforeALossStillShowsTheView(t *testing.T) {
	h := viewHost(2)
	r := &viewRun{driven: drivenClient(t, h)}
	r.open("summaries")
	add(h, "summary")
	held := rereads(r.answerAllAndCollect(r.deliver(h.poll(r.m))))
	if len(held) != 1 {
		t.Fatalf("setup: the snapshot read the view %d times", len(held))
	}
	r.deliver(refused)
	recovery := sentRequest(t, r.deliver(h.poll(r.m)), "snapshot")
	rejected := h.answer(recovery, "")
	rejected.err, rejected.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
	r.deliver(rejected)
	if sent := r.deliver(h.answer(held[0], "summaries")); len(sent) != 0 || ids(r.m.results) != "[1 3]" || r.m.notice != "database is locked" || !r.m.connected || r.m.choice.stale {
		t.Fatalf("the read sent before the loss: %d sent, results %s, notice %q, connected %t", len(sent), ids(r.m.results), r.m.notice, r.m.connected)
	}
	if snapshots := r.cursorPolls(4); snapshots != 0 || ids(r.m.results) != "[1 3]" || r.m.notice != "database is locked" {
		t.Fatalf("after the polls: %d snapshots, results %s, notice %q", snapshots, ids(r.m.results), r.m.notice)
	}
}

// The view read again is bounded: one read per snapshot that applies, at
// most one in flight, and nothing else sends one.
//
//   - A rejected read keeps the rows, marked, and the notice, and is not
//     sent again on quiet polls, only after the next snapshot that applies.
//   - Review 17 finding P2 4's first schedule: a read that cannot reach the
//     host is not sent again when an answer, here opening Tasks, reaches
//     it; Ctrl+R on Thread reads it again through its snapshot.
//   - At most one is in flight: snapshots that apply meanwhile send exactly
//     one more once it answers.
//   - Review 17 finding P2 4's second schedule: a held read rejected after a
//     second snapshot applied is followed by exactly the one read that
//     snapshot asked for, and no more.
//   - A second snapshot at the same position reads it again too, and Ctrl+R
//     on Results reads the view again rather than leaving it.
//   - The Results list opened before the answer ends the view: the answer
//     replaces nothing and later snapshots replace the results with theirs,
//     reading nothing.
//   - Another view opened is the one read again.
//   - A view the store no longer has, here after a replacement only the
//     snapshot reveals, is reported once the one read of it that snapshot
//     sends, alone, is not found, and the snapshot's results show under no
//     view.
func TestAViewReadAgainIsBounded(t *testing.T) {
	t.Parallel()
	t.Run("RejectedUntilTheNextSnapshot", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		r.m.notice = "earlier notice"
		rejected := h.answer(reread[0], "summaries")
		rejected.err, rejected.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
		if sent := r.deliver(rejected); len(sent) != 0 || r.m.notice != "earlier notice" || ids(r.m.results) != "[1]" || !r.m.connected || !r.marked() {
			t.Fatalf("the rejected read again: notice %q results %s, %d sent, marked %t", r.m.notice, ids(r.m.results), len(sent), r.marked())
		}
		for range 4 {
			sent := r.deliver(h.poll(r.m))
			if len(rereads(sent)) != 0 {
				t.Fatal("a quiet poll read the view again")
			}
			r.answerAll(sent)
		}
		add(h, "summary")
		if r.answerAll(r.deliver(h.poll(r.m))); ids(r.m.results) != "[1 4]" || r.marked() {
			t.Fatalf("the next snapshot did not read the view again: results %s, marked %t", ids(r.m.results), r.marked())
		}
	})
	t.Run("LostIsNotSentAgainOnAnotherAnswer", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		add(h, "summary")
		reread := rereads(r.release())
		lost := h.answer(reread[0], "summaries")
		lost.err, lost.value = errors.New("connection refused"), protocol.Response{}
		if sent := r.deliver(lost); len(sent) != 0 || !r.m.connected || r.m.choice.wanted || ids(r.m.results) != "[1]" || !r.marked() {
			t.Fatalf("the lost read again: connected %t, choice %+v, results %s, %d sent", r.m.connected, r.m.choice, ids(r.m.results), len(sent))
		}
		replies := r.answerAllAndCollect(r.run(r.m.gotoSurface("Tasks")))
		if len(rereads(replies)) != 0 || r.cursorPolls(4) != 0 || ids(r.m.results) != "[1]" || !r.marked() {
			t.Fatalf("after Tasks answered and the polls: %d reads again, results %s", len(rereads(replies)), ids(r.m.results))
		}
		r.m.surface = "Thread"
		sent := r.deliver(ctrlKey('r'))
		replies = r.answerAllAndCollect(sent)
		snapshots := slices.DeleteFunc(append(slices.Clone(sent), replies...), func(req response) bool { return req.command != "snapshot" })
		if len(snapshots) == 0 || len(rereads(replies)) != len(snapshots) || ids(r.m.results) != "[1 4]" || r.marked() {
			t.Fatalf("Ctrl+R: %d reads again for %d snapshots, results %s, marked %t", len(rereads(replies)), len(snapshots), ids(r.m.results), r.marked())
		}
	})
	t.Run("OneReadInFlight", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		for range 2 {
			add(h, "summary")
			if replies := r.answerAllAndCollect(r.deliver(h.poll(r.m))); len(rereads(replies)) != 0 || !r.m.choice.wanted || r.m.choice.out == 0 {
				t.Fatalf("a snapshot applied with a read in flight read the view again (%d, choice %+v)", len(rereads(replies)), r.m.choice)
			}
		}
		if views := r.answerViews(r.deliver(h.answer(reread[0], "summaries"))); views != 1 || ids(r.m.results) != "[1 4 5]" {
			t.Fatalf("after the read in flight answered: %d more, results %s", views, ids(r.m.results))
		}
		if r.cursorPolls(4) != 0 || ids(r.m.results) != "[1 4 5]" {
			t.Fatalf("after the polls: results %s", ids(r.m.results))
		}
	})
	t.Run("HeldReadRejectedAfterASecondSnapshot", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		held := rereads(r.release())
		add(h, "summary")
		r.answerAll(r.deliver(h.poll(r.m)))
		rejected := h.answer(held[0], "summaries")
		rejected.err, rejected.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
		sent := r.deliver(rejected)
		if len(sent) != 1 || !sent[0].own || !r.marked() {
			t.Fatalf("the rejection after a second snapshot sent %d requests, marked %t", len(sent), r.marked())
		}
		if views := r.answerViews(sent); views != 1 || ids(r.m.results) != "[1 4]" || r.marked() || r.cursorPolls(4) != 0 {
			t.Fatalf("after the one more read: %d reads, results %s, marked %t", views, ids(r.m.results), r.marked())
		}
	})
	t.Run("SecondSnapshotAtTheSamePosition", func(t *testing.T) {
		for _, surface := range []string{"Thread", "Results"} {
			h := viewHost(2)
			r := startViewRun(t, h, "note", false)
			r.answerViews(r.release())
			sequence := r.m.sequence
			r.m.surface = surface
			sent := r.deliver(ctrlKey('r'))
			replies := r.answerAllAndCollect(sent)
			all := append(sent, replies...)
			snapshots := slices.DeleteFunc(slices.Clone(all), func(req response) bool { return req.command != "snapshot" })
			if r.m.sequence != sequence || len(snapshots) == 0 || len(rereads(replies)) != len(snapshots) || ids(r.m.results) != "[1]" || slices.ContainsFunc(all, func(req response) bool { return req.command == "list-results" }) || r.m.choice.name != "summaries" {
				t.Fatalf("the refresh on %s at %d: %d views read again for %d snapshots, results %s, choice %+v", surface, r.m.sequence, len(rereads(replies)), len(snapshots), ids(r.m.results), r.m.choice)
			}
		}
	})
	t.Run("ResultsOpenedBeforeTheAnswer", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		r.answerAll(r.run(r.m.gotoSurface("Results")))
		r.answerAll(reread)
		if ids(r.m.results) != "[1 2 3]" || r.m.choice.name != "" || r.m.resultsFrom != nil {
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
		if len(reread) != 1 || ids(r.m.results) != "[2 3]" || r.m.resultsFrom.Name != "notes" {
			t.Fatalf("after the snapshot: %d views read again, results %s", len(reread), ids(r.m.results))
		}
		r.answerViews(reread)
		if ids(r.m.results) != "[2 3]" || r.m.resultsFrom.Name != "notes" || r.cursorPolls(4) != 0 {
			t.Fatalf("after the notes view was read again: results %s from %+v", ids(r.m.results), r.m.resultsFrom)
		}
	})
	t.Run("NoLongerSaved", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		// The store is replaced at 1, below what the client knew when the
		// waited snapshot was sent, without the summaries view.
		h.replace(1, false)
		h.results, h.views = []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}, []store.View{{Name: "notes", KindFilter: "note", Revision: 1}}
		sent := rereads(r.release())
		if len(sent) != 1 || r.m.choice.name != "summaries" || r.m.sequence != 1 || r.m.history != 1 {
			t.Fatalf("the snapshot without the view: %d views read again, chosen %q sequence %d history %d", len(sent), r.m.choice.name, r.m.sequence, r.m.history)
		}
		more := r.deliver(h.answer(sent[0], "summaries"))
		if len(more) != 0 || ids(r.m.results) != "[1]" || r.m.results[0].Kind != "note" || r.m.choice.name != "" || r.m.resultsFrom != nil || !strings.Contains(r.m.notice, "View summaries is no longer saved") {
			t.Fatalf("the read alone, not found: %d sent, results %+v from %+v notice %q", len(more), r.m.results, r.m.resultsFrom, r.m.notice)
		}
		if r.cursorPolls(4) != 0 || ids(r.m.results) != "[1]" {
			t.Fatalf("after the polls: results %s", ids(r.m.results))
		}
		r.heads("after the polls", "")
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
		subject := map[bool]string{true: d.m.choice.name}[sent[0].own]
		reply := d.deliver(d.h.answer(sent[0], subject))
		all = append(all, reply...)
		sent = append(sent[1:], reply...)
	}
	d.t.Fatal("the client kept sending requests")
	return all
}

// chosen makes the operator's choice that msg, a made-up answer to a
// Results list or a /view-open, answers, numbers its read as sent, and
// returns msg carrying it.
func chosen(m model, msg response) (model, response) {
	name := ""
	if msg.command == "open-view" {
		name = msg.value.View.Name
	}
	m, _ = m.chooseResults(name).readResults(protocol.Request{Command: msg.command, Name: name})
	return m, answering(m, msg)
}

// answering is msg, a made-up answer to the Results list or /view-open m
// last sent, carrying the number of that read and the view it reads.
func answering(m model, msg response) response {
	msg.resultsRead = m.choice.sent
	if msg.command == "open-view" && msg.value.View != nil {
		msg.name = msg.value.View.Name
	}
	return msg
}
