package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 22's code findings: a snapshot below what the
// client knew, which starts a new store history, delivered after a list was
// answered while it was in flight; and a snapshot lacking the chosen view
// delivered while a read of that view is sent and unanswered.

// backwards is one schedule of review 22 finding P2 1 on surface s: the
// host is at 10 holding row 1 of every selectable list, and Thread's
// snapshot waits behind the Connections list and is sent knowing 10.
//
// newStoreFirst is the reviewer's order: the store is replaced at 1, still
// holding row 1, the host reads the snapshot there, and the replaced store
// then reaches 2 with row 2, which the operator reads and selects. Without
// it the list is read from the old store, at 10 with row 2 added, and
// selected, and the host reads the snapshot from a store replaced at 1
// holding row 1 alone.
//
// Either way the snapshot, below the 10 the client knew, starts a new
// history and must leave the list and its selection as shown and owe a
// confirmation, and five cursor polls end on the host's rows.
func backwards(t *testing.T, s selectable, newStoreFirst bool) {
	h := selectionHost(t)
	h.sequence, h.next = 10, 10
	d := drivenClient(t, h)
	held := heldThread(t, d, "")
	old := *h
	var snapshot response
	if newStoreFirst {
		h.replace(1, false)
		snapshot = h.answer(held, "")
		h.sequence, h.next = 2, 2
		s.add(h, 2)
	} else {
		h.sequence, h.next = 11, 11
		s.add(h, 2)
	}
	d.answerAll(s.open(d))
	shown := shownList(d.m, s.list)
	if want := shownList(shownBy(h.snapshot()), s.list); shown != want {
		t.Fatalf("setup: the surface shows %s, want %s", shown, want)
	}
	d.m = s.choose(d.m, 2).reconcileSelections()
	if got := s.selected(d.m); got != s.want(2) {
		t.Fatalf("setup: selected %s", got)
	}
	if !newStoreFirst {
		*h = old
		h.replace(1, false)
		snapshot = h.answer(held, "")
	}
	d.answerAll(d.deliver(snapshot))
	if d.m.history == 0 || d.m.sequence != 1 {
		t.Fatalf("setup: the snapshot at 1 did not start a new history (history %d, sequence %d)", d.m.history, d.m.sequence)
	}
	if got := shownList(d.m, s.list); got != shown || s.selected(d.m) != s.want(2) || !d.m.reads.confirm {
		t.Fatalf("the snapshot below what the client knew: %s selected %s, confirmation owed %t; want %s selected %s, owed", got, s.selected(d.m), d.m.reads.confirm, shown, s.want(2))
	}
	d.cursorPolls(5)
	want := shownList(shownBy(h.snapshot()), s.list)
	if got := shownList(d.m, s.list); got != want || d.m.reads.confirm {
		t.Fatalf("after five polls: %s, confirmation owed %t; want the host's %s", got, d.m.reads.confirm, want)
	}
	if newStoreFirst && s.selected(d.m) != s.want(2) {
		t.Fatalf("after five polls: selected %s, want %s", s.selected(d.m), s.want(2))
	}
}

// Review 22 finding P2 1 and its class: a snapshot that starts a new store
// history leaves every list it carries that an answer wrote after it was
// sent, with its selection, and owes the confirmation that installs the
// host's rows; on every surface whose list a snapshot carries and whose
// rows the operator selects, with the list read from the new store or the
// old one.
func TestABackwardsSnapshotLeavesAListAnsweredAfterItWasSent(t *testing.T) {
	t.Parallel()
	for _, s := range selectables(t) {
		for _, newStoreFirst := range []bool{true, false} {
			t.Run(s.surface+map[bool]string{true: "/NewStoreFirst", false: "/OldStoreFirst"}[newStoreFirst], func(t *testing.T) {
				backwards(t, s, newStoreFirst)
			})
		}
	}
}

// outstandingView is one schedule of review 22 finding P2 2: at 3 the host
// holds summary 1 and note 2, and the operator types /view-open summaries,
// whose read is held, unread. The host then moves to 4, a poll reports it,
// and the host reads its snapshot without the summaries view.
//
//   - savedLater is the reviewer's first schedule: only the notes view is
//     saved at first, the summaries view is saved at 5 before the host reads
//     the open, and a cursor poll applies the snapshot at 5 before the open
//     is delivered.
//   - Without it, the summaries view is saved at first, removed at 4, and
//     saved again in a store replaced at 4 before the host reads the open.
//   - openFirst delivers the open before the snapshot at 4.
//   - removed leaves the view removed, so the open fails.
//   - rejected rejects the open after the snapshot at 5, which lists the
//     view, settled the decision: the rows are marked, and the choice stays.
//   - ownRejected rejects the client's own read after the open succeeded
//     and settled the decision: the rows are marked, and the choice stays.
//
// The client's own read of the view that a snapshot applying while the view
// is chosen sends is held until both answers are delivered, so the
// operator's open is the answer that decides.
type outstandingView struct {
	savedLater, openFirst, removed, rejected, ownRejected bool
}

func (s outstandingView) run(t *testing.T) {
	h := viewHost(2)
	h.sequence, h.next = 3, 3
	if s.savedLater {
		h.views = h.views[:1]
	}
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	h.sequence, h.next = 4, 4
	h.views = slices.DeleteFunc(openable(), func(view store.View) bool { return view.Name == "summaries" })
	snapshot := h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")
	switch {
	case s.removed:
	case s.savedLater:
		h.sequence, h.next = 5, 5
		h.views = openable()
	default:
		h.replace(4, false)
		h.views = openable()
	}
	opened := h.answer(open, "summaries")
	if s.rejected {
		opened = failedList(opened, locked)
	}
	answers := []response{snapshot, opened}
	if s.openFirst {
		answers = []response{opened, snapshot}
	}
	var own []response
	answered := func(sent []response) {
		own = append(own, rereads(sent)...)
		d.answerAll(slices.DeleteFunc(sent, func(req response) bool { return req.own }))
	}
	for i, answer := range answers {
		answered(d.deliver(answer))
		if s.savedLater && i == 0 && !s.openFirst {
			answered(d.deliver(h.poll(d.m)))
		}
	}
	if s.rejected && (d.m.choice.name != "summaries" || !d.m.choice.stale || strings.Contains(d.m.notice, "no longer saved")) {
		t.Fatalf("the rejected open: chosen %q marked %t notice %q; want summaries kept and marked", d.m.choice.name, d.m.choice.stale, d.m.notice)
	}
	for _, req := range own {
		answer := h.answer(req, "summaries")
		if s.ownRejected {
			answer = failedList(answer, locked)
		}
		d.answerAll(d.deliver(answer))
	}
	if s.ownRejected && (d.m.choice.name != "summaries" || !d.m.choice.stale || ids(d.m.results) != "[1]" || strings.Contains(d.m.notice, "no longer saved")) {
		t.Fatalf("the rejected read of the view after the open: chosen %q marked %t results %s notice %q; want summaries [1] kept and marked", d.m.choice.name, d.m.choice.stale, ids(d.m.results), d.m.notice)
	}
	switch {
	case s.removed:
		if d.m.choice.name != "" || ids(d.m.results) != "[1 2]" || !strings.Contains(d.m.notice, "View summaries is no longer saved") {
			t.Fatalf("the failed open: chosen %q results %s notice %q; want the newest results and the notice", d.m.choice.name, ids(d.m.results), d.m.notice)
		}
	case s.openFirst:
		// With nothing outstanding when the snapshot sent after the choice
		// applies, it ends the choice, as before.
		if d.m.choice.name != "" || ids(d.m.results) != "[1 2]" || !strings.Contains(d.m.notice, "View summaries is no longer saved") {
			t.Fatalf("the snapshot after the open: chosen %q results %s notice %q; want the newest results and the notice", d.m.choice.name, ids(d.m.results), d.m.notice)
		}
	default:
		if d.m.choice.name != "summaries" || ids(d.m.results) != "[1]" || strings.Contains(d.m.notice, "no longer saved") {
			t.Fatalf("both answers: chosen %q results %s notice %q; want summaries [1], no notice", d.m.choice.name, ids(d.m.results), d.m.notice)
		}
	}
	chosen, results := d.m.choice.name, ids(d.m.results)
	d.cursorPolls(5)
	if d.m.choice.name != chosen || ids(d.m.results) != results {
		t.Fatalf("after five polls: chosen %q results %s; want %q %s", d.m.choice.name, ids(d.m.results), chosen, results)
	}
}

// Review 22 finding P2 2, both reviewer schedules, both delivery orders, and
// the removal that the failed open then confirms: a snapshot that lacks the
// chosen view does not end the choice while a read of the view is
// outstanding; that read's answer decides.
func TestAViewReadOutstandingDecidesASnapshotLackingIt(t *testing.T) {
	t.Parallel()
	for _, s := range []outstandingView{{savedLater: true}, {}, {savedLater: true, openFirst: true}, {openFirst: true}, {removed: true}, {savedLater: true, rejected: true}, {ownRejected: true}} {
		name := map[bool]string{true: "SavedLater", false: "Restored"}[s.savedLater] + map[bool]string{true: "/OpenFirst", false: "/SnapshotFirst"}[s.openFirst]
		switch {
		case s.removed:
			name = "Removed"
		case s.rejected:
			name = "SavedLater/OpenRejected"
		case s.ownRejected:
			name = "Restored/SnapshotFirst/OwnRejected"
		}
		t.Run(name, s.run)
	}
}

// The client's own read of the view decides as the operator's does: the
// view is open and shown; it is removed at 4 and the snapshot a poll takes
// lacks it while the client's own read, sent after the snapshot before,
// is held. Saved again before that read, the view stays; still removed, the
// failed read ends the choice with the notice.
func TestTheClientsOwnViewReadDecidesASnapshotLackingIt(t *testing.T) {
	t.Parallel()
	for _, restored := range []bool{true, false} {
		t.Run(map[bool]string{true: "Restored", false: "Removed"}[restored], func(t *testing.T) {
			h := viewHost(3)
			d := drivenClient(t, h)
			typed, cmd := typeCommand(t, d.m, "/view-open summaries")
			d.answerAll(d.run(typed, cmd))
			add(h, "note")
			sent := d.deliver(h.poll(d.m))
			own := sentRequest(t, d.deliver(h.answer(sentRequest(t, sent, "snapshot"), "")), "open-view")
			if !own.own {
				t.Fatal("setup: the read of the view is not the client's own")
			}
			add(h, "note")
			h.views = slices.DeleteFunc(openable(), func(view store.View) bool { return view.Name == "summaries" })
			again := d.deliver(h.poll(d.m))
			if more := d.deliver(h.answer(sentRequest(t, again, "snapshot"), "")); len(rereads(more)) != 0 {
				t.Fatalf("setup: the snapshot sent %d reads of the view while the client's read is in flight", len(rereads(more)))
			}
			if d.m.choice.name != "summaries" || strings.Contains(d.m.notice, "no longer saved") {
				t.Fatalf("the snapshot lacking the view: chosen %q notice %q; want summaries kept until the read answers", d.m.choice.name, d.m.notice)
			}
			if restored {
				h.views = openable()
			}
			d.answerAll(d.deliver(h.answer(own, "summaries")))
			switch {
			case restored && (d.m.choice.name != "summaries" || ids(d.m.results) != "[1]"):
				t.Fatalf("the read of the restored view: chosen %q results %s; want summaries [1]", d.m.choice.name, ids(d.m.results))
			case !restored && (d.m.choice.name != "" || ids(d.m.results) != ids(h.results) || !strings.Contains(d.m.notice, "View summaries is no longer saved")):
				t.Fatalf("the failed read: chosen %q results %s notice %q; want the newest results and the notice", d.m.choice.name, ids(d.m.results), d.m.notice)
			}
		})
	}
}

// Opening Results while a snapshot that lacked the chosen view waits on
// the view's reads is the operator's new choice: the newest results show,
// and the reads' failures, of a view no longer chosen, change no results
// and say nothing of the view.
func TestOpeningResultsEndsAnOutstandingDecision(t *testing.T) {
	t.Parallel()
	h := viewHost(3)
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	h.sequence, h.next = 4, 4
	h.views = slices.DeleteFunc(openable(), func(view store.View) bool { return view.Name == "summaries" })
	own := sentRequest(t, d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")), "open-view")
	if d.m.choice.name != "summaries" {
		t.Fatalf("setup: chosen %q", d.m.choice.name)
	}
	d.answerAll(d.run(d.m.gotoSurface("Results")))
	d.answerAll(d.deliver(h.answer(open, "summaries")))
	d.answerAll(d.deliver(h.answer(own, "summaries")))
	if d.m.choice.name != "" || ids(d.m.results) != ids(h.results) || d.m.choice.stale || strings.Contains(d.m.notice, "no longer saved") {
		t.Fatalf("the failed read of the view no longer chosen: chosen %q results %s marked %t notice %q; want the newest results, unmarked, no view notice", d.m.choice.name, ids(d.m.results), d.m.choice.stale, d.m.notice)
	}
}
