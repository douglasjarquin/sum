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

// These tests follow review 15's second finding and its neighbors: a saved
// view the operator opens while a snapshot waits, which that snapshot
// cannot know to be as new, stays on screen and is read again once after
// the snapshot applies.

// viewHost is a host at sequence n with summary 1 and notes 2 to n.
func viewHost(n int64) *storeHost {
	h := &storeHost{sequence: n, next: n, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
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

// Review 15 finding P2 2, the reviewer's schedule with the store's limits,
// as on main: with only the list opening Connections slow, the operator
// opens the summaries view while Thread's snapshot waits, after a note the
// client has not polled for. The snapshot, at the note's sequence, cannot
// know the view's rows are as new, so it leaves them on screen, selection
// and all, and the client reads the view once again; its answer shows the
// view, untruncated. On main the snapshot answered before the view opened,
// so main shows the view too. Thread, opened before the view is read again,
// shows the view's rows under its name. Neighbors: the same without a
// truncated projection, where a selection still in the view stays.
func TestAWaitedSnapshotReadsTheViewItWouldReplaceAgain(t *testing.T) {
	for _, c := range []struct {
		name     string
		n        int64
		kind     string
		selected int64
		final    string
	}{
		{name: "TruncatedProjection", n: 100, kind: "note", selected: 1, final: "[1]"},
		{name: "Untruncated", n: 2, kind: "note", selected: 1, final: "[1]"},
		{name: "UntruncatedSelectionKept", n: 2, kind: "summary", selected: 3, final: "[1 3]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := viewHost(c.n)
			r := startViewRun(t, h, c.kind, false)
			r.m.selectedResultID = c.selected
			before := ids(r.m.results)
			sent := r.release()
			if r.m.sequence != h.sequence {
				t.Fatalf("the snapshot that waited did not apply: sequence %d, want %d", r.m.sequence, h.sequence)
			}
			r.shows("after the snapshot that waited", before, c.selected)
			r.m.surface = "Thread"
			thread := r.m.View().Content
			r.m.surface = "Results"
			if !strings.Contains(thread, "View summaries") || !strings.Contains(thread, "Result 1 · summary") || strings.Contains(thread, "· note ·") || strings.Contains(thread, "Result 2 ·") {
				t.Fatalf("Thread shows the snapshot's results under the view's name:\n%s", thread)
			}
			reread := rereads(sent)
			if len(reread) != 1 || len(sent) != 1 || !reread[0].reread || reread[0].operator || reread[0].interactive || reread[0].history != r.m.history || reread[0].known != h.sequence {
				t.Fatalf("the client sent %d requests, %d views read again: %+v", len(sent), len(reread), reread)
			}
			r.m.notice = "earlier notice"
			if r.answerAll(reread); r.m.notice != "earlier notice" || r.m.view == nil || r.m.view.Name != "summaries" {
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

// A view that need not be read again is not: one known to be as new as the
// snapshot, because the client had polled for the note before the view
// opened, stays at no cost; one the operator left for the Results list
// before the snapshot applied is replaced by the snapshot's results, as
// main replaces it; and a view inspected meanwhile changes nothing the
// read again shows but the header, which the read again leaves.
func TestAViewIsReadAgainOnlyWhenTheSnapshotWouldReplaceIt(t *testing.T) {
	t.Run("KnownToBeAsNew", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", true)
		if sent := r.release(); len(rereads(sent)) != 0 {
			t.Fatalf("the client read a view known to be as new again (sent %d)", len(sent))
		}
		r.shows("after the snapshot", "[1]", 1)
		if r.cursorPolls(4) != 0 {
			t.Fatal("the polls took a snapshot")
		}
		r.shows("after the polls", "[1]", 1)
	})
	t.Run("LeftForTheResultsList", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		r.answerAll(r.run(r.m.gotoSurface("Results")))
		if sent := r.release(); len(rereads(sent)) != 0 {
			t.Fatalf("the client read the view it left again (sent %d)", len(sent))
		}
		r.shows("after the snapshot", "[1 2 3]", 1)
		if r.cursorPolls(4) != 0 {
			t.Fatal("the polls took a snapshot")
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
		r.answerAll(r.deliver(h.answer(reread[0], "notes")))
		if ids(r.m.results) != "[2 3]" || r.m.view.Name != "notes" || r.cursorPolls(4) != 0 {
			t.Fatalf("after the notes view was read again: results %s view %s", ids(r.m.results), r.m.view.Name)
		}
	})
	t.Run("AnotherViewInspected", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		inspected := &store.View{Name: "notes", KindFilter: "note"}
		r.deliver(response{command: "inspect-view", history: r.m.history, known: r.m.known, value: protocol.Response{View: inspected}})
		reread := rereads(r.release())
		if len(reread) != 1 || ids(r.m.results) != "[1]" {
			t.Fatalf("after the snapshot: %d views read again, results %s", len(reread), ids(r.m.results))
		}
		r.answerAll(reread)
		if ids(r.m.results) != "[1]" || r.m.view != inspected {
			t.Fatalf("after the view was read again: results %s view %+v", ids(r.m.results), r.m.view)
		}
	})
}

// The view read again is the client's own and bounded: once rejected or
// unable to reach the host it shows its error and is not sent again; once
// the operator opens the Results list before it answers, its answer
// replaces nothing; and a second snapshot that waits reads the view again
// only if the view's rows it leaves were written while it waited, at most
// once for each snapshot that applies. A snapshot applied before the
// answer, asked for after the view's rows were written, replaces them as
// main's later snapshot does, and the answer then replaces nothing.
func TestAViewReadAgainEndsBounded(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
	}{
		{"Rejected", &protocol.Rejection{Message: "view not found"}},
		{"UnableToReachTheHost", errors.New("connection refused")},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := viewHost(2)
			r := startViewRun(t, h, "note", false)
			reread := rereads(r.release())
			answer := h.answer(reread[0], "")
			answer.err, answer.value = c.err, protocol.Response{}
			if sent := r.deliver(answer); len(rereads(sent)) != 0 || r.m.notice != c.err.Error() || ids(r.m.results) != "[1]" {
				t.Fatalf("the failed read again: notice %q results %s, %d sent", r.m.notice, ids(r.m.results), len(sent))
			}
			for range 4 {
				if sent := r.deliver(h.poll(r.m)); len(rereads(sent)) != 0 {
					t.Fatal("a poll read the view again")
				} else {
					r.answerAll(sent)
				}
			}
		})
	}
	t.Run("ResultsOpenedBeforeTheAnswer", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		r.answerAll(r.run(r.m.gotoSurface("Results")))
		r.answerAll(reread)
		if ids(r.m.results) != "[1 2 3]" || r.m.view.Name != "summaries" {
			t.Fatalf("the late view read again replaced the Results list: %s", ids(r.m.results))
		}
	})
	t.Run("SecondSnapshotWaitsForTheAnswer", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		// The list opening Connections again holds the slot; a note the
		// client polls for asks for a second snapshot, which waits.
		r.list = sentRequest(t, r.run(r.m.wantRead(readList, "")), "list-connections")
		add(h, "note")
		if sent := r.deliver(h.poll(r.m)); len(sent) != 0 || !r.m.reads.wanted[readSnapshot] {
			t.Fatalf("setup: the second snapshot did not wait (sent %d)", len(sent))
		}
		r.answerAll(reread)
		second := rereads(r.release())
		if len(second) != 1 || ids(r.m.results) != "[1]" {
			t.Fatalf("the second snapshot: %d views read again, results %s", len(second), ids(r.m.results))
		}
		r.answerAll(second)
		if ids(r.m.results) != "[1]" || r.cursorPolls(4) != 0 {
			t.Fatalf("after the second read again: results %s", ids(r.m.results))
		}
	})
	t.Run("SecondSnapshotAppliesBeforeTheAnswer", func(t *testing.T) {
		h := viewHost(2)
		r := startViewRun(t, h, "note", false)
		reread := rereads(r.release())
		add(h, "note")
		if sent := r.deliver(h.poll(r.m)); len(rereads(r.answerAllAndCollect(sent))) != 0 {
			t.Fatal("the second snapshot read the view again")
		}
		if ids(r.m.results) != "[1 2 3 4]" {
			t.Fatalf("the second snapshot: results %s", ids(r.m.results))
		}
		r.answerAll(reread)
		if ids(r.m.results) != "[1 2 3 4]" || r.cursorPolls(4) != 0 {
			t.Fatalf("the late view read again replaced the second snapshot's results: %s", ids(r.m.results))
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
		reply := d.deliver(d.h.answer(sent[0], ""))
		all = append(all, reply...)
		sent = append(sent[1:], reply...)
	}
	d.t.Fatal("the client kept sending requests")
	return all
}
