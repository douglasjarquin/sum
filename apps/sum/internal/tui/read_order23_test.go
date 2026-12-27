package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 23's code findings: a snapshot lacking the
// chosen view while more than one read of it is outstanding, decided by the
// first answer instead of the last; and a typed open whose failure ends the
// choice leaving the selected result off the rows shown.

// withoutSummaries is the two views the tests open, less summaries.
func withoutSummaries() []store.View {
	return slices.DeleteFunc(openable(), func(view store.View) bool { return view.Name == "summaries" })
}

// selectionShown fails t unless the selected result is among the results
// shown, or none is selected while none is shown.
func selectionShown(t *testing.T, when string, m model) {
	t.Helper()
	shown := slices.ContainsFunc(m.results, func(result store.Result) bool { return result.ID == m.selectedResultID })
	if !shown && (len(m.results) > 0 || m.selectedResultID != 0) {
		t.Fatalf("%s: results %s select %d, which is not shown", when, ids(m.results), m.selectedResultID)
	}
}

// laterRead is review 23 finding P2 1's schedule: the host is at 3 with
// summary 1 and note 2, and the operator opens summaries, answered. At 4 a
// poll applies a snapshot listing it, and the client's own read of the
// view, A, is held. The operator types /view-open summaries again, and its
// read, B, is held. At 5 summaries is removed, the host reads A then, not
// found, and a cursor poll applies a snapshot lacking the view while A and
// B are outstanding.
//
// restore says how summaries comes back before B is read: "poll" saves it
// at 6 and a cursor poll applies that snapshot, listing it; "equal"
// replaces the store at 5, as it was before the removal, with no poll;
// "summary" saves it again with a new summary 6 at 6, with no poll.
// laterFirst delivers B before A; otherwise A's failure is delivered first,
// and the client's own read it sends then is answered last.
//
// The later read B is the one that decides: it succeeds, so the view stays
// chosen and shows the host's rows, with no notice, through five polls.
type laterRead struct {
	restore    string
	laterFirst bool
}

func (s laterRead) run(t *testing.T) {
	h := viewHost(2)
	h.sequence, h.next = 3, 3
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	d.answerAll(d.run(typed, cmd))
	h.sequence, h.next = 4, 4
	own := sentRequest(t, d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")), "open-view")
	typed, cmd = typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	h.sequence, h.next = 5, 5
	h.views = withoutSummaries()
	failed := h.answer(own, "summaries")
	if more := d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")); len(rereads(more)) != 0 {
		t.Fatalf("setup: the snapshot sent %d reads of the view while the client's read is in flight", len(rereads(more)))
	}
	if d.m.choice.name != "summaries" {
		t.Fatalf("setup: the snapshot lacking the view with two reads outstanding ended the choice (notice %q)", d.m.notice)
	}
	var held []response
	restore := func() {
		switch s.restore {
		case "poll":
			h.sequence, h.next = 6, 6
			h.views = openable()
			held = append(held, rereads(d.deliverAnswering(h.poll(d.m)))...)
		case "equal":
			h.replace(5, false)
			h.views = openable()
		case "summary":
			h.views = openable()
			add(h, "summary")
		}
	}
	if s.laterFirst {
		restore()
		held = append(held, rereads(d.deliver(h.answer(open, "summaries")))...)
		held = append(held, rereads(d.deliver(failed))...)
	} else {
		held = append(held, rereads(d.deliver(failed))...)
		if d.m.choice.name != "summaries" || strings.Contains(d.m.notice, "no longer saved") {
			t.Fatalf("the older read's failure with the operator's later read outstanding: chosen %q notice %q; want summaries kept", d.m.choice.name, d.m.notice)
		}
		restore()
		held = append(held, rereads(d.deliver(h.answer(open, "summaries")))...)
	}
	want := ids(h.viewed("summaries"))
	if d.m.choice.name != "summaries" || ids(d.m.results) != want || d.m.resultsFrom == nil || d.m.resultsFrom.Name != "summaries" || strings.Contains(d.m.notice, "no longer saved") {
		t.Fatalf("the operator's successful open: chosen %q results %s from %+v notice %q; want summaries %s, no notice", d.m.choice.name, ids(d.m.results), d.m.resultsFrom, d.m.notice, want)
	}
	for _, req := range held {
		d.answerAll(d.deliver(h.answer(req, "summaries")))
	}
	d.cursorPolls(5)
	if d.m.choice.name != "summaries" || ids(d.m.results) != want || d.m.choice.stale || strings.Contains(d.m.notice, "no longer saved") {
		t.Fatalf("after five polls: chosen %q results %s marked %t notice %q; want summaries %s, unmarked, no notice", d.m.choice.name, ids(d.m.results), d.m.choice.stale, d.m.notice, want)
	}
	selectionShown(t, "after five polls", d.m)
}

// deliverAnswering delivers msg and answers every request sent in reply
// but the client's own reads of the view, which it returns unanswered.
func (d *driven) deliverAnswering(msg any) []response {
	var own []response
	sent := d.deliver(msg)
	for len(sent) > 0 {
		req := sent[0]
		sent = sent[1:]
		if req.own {
			own = append(own, req)
			continue
		}
		sent = append(sent, d.deliver(d.h.answer(req, ""))...)
	}
	return own
}

// Review 23 finding P2 1, both reviewer variants and the store-host one, in
// both answer orders: an older read's failure does not end the choice while
// the operator's later read of it is outstanding, and that read's success
// keeps it.
func TestTheLastOutstandingReadOfAViewDecidesASnapshotLackingIt(t *testing.T) {
	t.Parallel()
	for _, restore := range []string{"poll", "equal", "summary"} {
		for _, laterFirst := range []bool{false, true} {
			s := laterRead{restore: restore, laterFirst: laterFirst}
			t.Run(restore+map[bool]string{true: "/LaterFirst", false: "/OlderFirst"}[laterFirst], s.run)
		}
	}
}

// pairedReads is a snapshot lacking the chosen view while two reads of it
// of the same choice are outstanding: the operator's open, B, and the
// client's own read, C, sent after it when the snapshot applies. The host
// is at 3 with summary 1 and notes 2 and 3; at 4 the view is removed and a
// cursor poll applies a snapshot lacking it.
//
// bFails reads B before the view is saved again, so it is not found;
// otherwise both are read after. cFails rejects C. cFirst delivers C
// before B.
//
// The latest read sent, C, decides once it is answered: a success keeps
// the view, a failure ends the choice with the snapshot's results and the
// notice, and B, answered after it, changes nothing. B answered first
// decides only by succeeding; its failure waits for C.
type pairedReads struct {
	bFails, cFails, cFirst bool
}

func (s pairedReads) run(t *testing.T) {
	h := viewHost(3)
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	h.sequence, h.next = 4, 4
	h.views = withoutSummaries()
	snapshot := h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")
	newest := ids(snapshot.value.Snapshot.Results)
	own := sentRequest(t, d.deliver(snapshot), "open-view")
	if d.m.choice.name != "summaries" {
		t.Fatalf("setup: chosen %q", d.m.choice.name)
	}
	if !s.bFails {
		h.views = openable()
	}
	answers := []response{h.answer(open, "summaries")}
	h.views = openable()
	answers = append(answers, h.answer(own, "summaries"))
	if s.cFails {
		answers[1] = failedList(answers[1], locked)
	}
	if s.cFirst {
		answers[0], answers[1] = answers[1], answers[0]
	}
	ended := func(when string) {
		if d.m.choice.name != "" || ids(d.m.results) != newest || !strings.Contains(d.m.notice, "View summaries is no longer saved") {
			t.Fatalf("%s: chosen %q results %s notice %q; want the snapshot's %s and the notice", when, d.m.choice.name, ids(d.m.results), d.m.notice, newest)
		}
	}
	d.answerAll(d.deliver(answers[0]))
	selectionShown(t, "the first answer", d.m)
	switch {
	case s.cFirst && s.cFails:
		ended("the latest read failed")
	case !s.cFirst && d.m.choice.name != "summaries":
		t.Fatalf("the operator's answer with the client's later read outstanding: chosen %q notice %q; want summaries kept", d.m.choice.name, d.m.notice)
	}
	d.answerAll(d.deliver(answers[1]))
	selectionShown(t, "the second answer", d.m)
	switch {
	case s.cFirst && s.cFails:
		// The operator's answer, of a view no longer chosen, replaces the
		// notice as any answer does, and changes no results.
		if d.m.choice.name != "" || ids(d.m.results) != newest {
			t.Fatalf("the operator's answer after the choice ended: chosen %q results %s; want the snapshot's %s", d.m.choice.name, ids(d.m.results), newest)
		}
		return
	case s.cFails && s.bFails:
		ended("the latest read failed after the operator's")
		return
	}
	if d.m.choice.name != "summaries" || ids(d.m.results) != "[1]" || strings.Contains(d.m.notice, "no longer saved") {
		t.Fatalf("a success decided: chosen %q results %s notice %q; want summaries [1]", d.m.choice.name, ids(d.m.results), d.m.notice)
	}
	if d.m.choice.stale != s.cFails {
		t.Fatalf("a success decided: marked %t, want %t", d.m.choice.stale, s.cFails)
	}
}

// Review 23 finding P2 1's neighbors: two reads of one choice outstanding,
// each failing or succeeding, in both answer orders.
func TestAnyReadOfTheChoiceSucceedingKeepsAViewASnapshotLacked(t *testing.T) {
	t.Parallel()
	for _, s := range []pairedReads{{}, {cFirst: true}, {bFails: true}, {bFails: true, cFirst: true}, {cFails: true}, {cFails: true, cFirst: true}, {bFails: true, cFails: true}, {bFails: true, cFails: true, cFirst: true}} {
		name := map[bool]string{true: "OperatorFails", false: "OperatorSucceeds"}[s.bFails] + map[bool]string{true: "/OwnFails", false: "/OwnSucceeds"}[s.cFails] + map[bool]string{true: "/OwnFirst", false: "/OperatorFirst"}[s.cFirst]
		t.Run(name, s.run)
	}
}

// A read sent for a previous choice of the view never decides the current
// one: the client's own read A, sent before the operator typed /view-open
// summaries again, answers after a snapshot lacking the view. Read before
// the removal, its success does not keep the view, and the current choice's
// failed reads end it; read after it, its failure does not end the view,
// and the current choice's success keeps it.
func TestAReadOfAPreviousChoiceNeverDecidesTheCurrentOne(t *testing.T) {
	t.Parallel()
	for _, priorSucceeds := range []bool{true, false} {
		t.Run(map[bool]string{true: "PriorSucceeds", false: "PriorFails"}[priorSucceeds], func(t *testing.T) {
			h := viewHost(2)
			h.sequence, h.next = 3, 3
			d := drivenClient(t, h)
			typed, cmd := typeCommand(t, d.m, "/view-open summaries")
			d.answerAll(d.run(typed, cmd))
			h.sequence, h.next = 4, 4
			own := sentRequest(t, d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")), "open-view")
			prior := h.answer(own, "summaries")
			typed, cmd = typeCommand(t, d.m, "/view-open summaries")
			open := sentRequest(t, d.run(typed, cmd), "open-view")
			h.sequence, h.next = 5, 5
			h.views = withoutSummaries()
			if !priorSucceeds {
				prior = h.answer(own, "summaries")
			}
			snapshot := h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")
			newest := ids(snapshot.value.Snapshot.Results)
			d.deliver(snapshot)
			held := rereads(d.deliver(prior))
			if d.m.choice.name != "summaries" || strings.Contains(d.m.notice, "no longer saved") {
				t.Fatalf("the previous choice's read: chosen %q notice %q; want summaries kept", d.m.choice.name, d.m.notice)
			}
			if !priorSucceeds {
				h.views = openable()
			}
			held = append(held, rereads(d.deliver(h.answer(open, "summaries")))...)
			for _, req := range held {
				d.answerAll(d.deliver(h.answer(req, "summaries")))
			}
			selectionShown(t, "the current choice's reads", d.m)
			switch {
			case priorSucceeds && (d.m.choice.name != "" || ids(d.m.results) != newest || !strings.Contains(d.m.notice, "View summaries is no longer saved")):
				t.Fatalf("the current choice's failed reads: chosen %q results %s notice %q; want the snapshot's %s and the notice", d.m.choice.name, ids(d.m.results), d.m.notice, newest)
			case !priorSucceeds && (d.m.choice.name != "summaries" || ids(d.m.results) != "[1]" || strings.Contains(d.m.notice, "no longer saved")):
				t.Fatalf("the current choice's success: chosen %q results %s notice %q; want summaries [1]", d.m.choice.name, ids(d.m.results), d.m.notice)
			}
		})
	}
}

// Review 23 finding P2 3: the newest results show with summary 1 selected,
// the operator types /view-open summaries, held, and the store is replaced
// at 4 without the view and with only note 2. The snapshot a poll takes
// lacks the view, and the client's own read it sends is held. Whichever
// read fails last ends the choice with the snapshot's [2], and the
// selection follows it: after every answer, the selected result is shown.
//
// OwnInFlight has the view chosen and shown already, summary 1 selected,
// with the client's own read in flight when the operator types /view-open
// summaries again, so the snapshot sends no read after the typed one, and
// the typed open's failure is the latest read's: it ends the choice on the
// typed answer's path, and the client's own later failure changes nothing.
func TestAFailedTypedOpenThatEndsTheChoiceKeepsTheSelectionShown(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"TypedFirst", "OwnFirst", "OwnInFlight"} {
		t.Run(mode, func(t *testing.T) {
			h := viewHost(2)
			h.sequence, h.next = 3, 3
			d := drivenClient(t, h)
			var held []response
			if mode == "OwnInFlight" {
				typed, cmd := typeCommand(t, d.m, "/view-open summaries")
				d.answerAll(d.run(typed, cmd))
				h.sequence, h.next = 4, 4
				held = rereads(d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")))
			}
			d.m.selectedResultID = 1
			typed, cmd := typeCommand(t, d.m, "/view-open summaries")
			open := sentRequest(t, d.run(typed, cmd), "open-view")
			h.replace(h.sequence+1, false)
			h.results = slices.DeleteFunc(slices.Clone(h.results), func(result store.Result) bool { return result.ID != 2 })
			h.views = withoutSummaries()
			held = append(held, rereads(d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")))...)
			selectionShown(t, "the snapshot", d.m)
			if len(held) != 1 {
				t.Fatalf("setup: %d reads of the view held, want one", len(held))
			}
			answers := []response{h.answer(open, "summaries"), h.answer(held[0], "summaries")}
			if mode == "OwnFirst" {
				answers[0], answers[1] = answers[1], answers[0]
			}
			for i, answer := range answers {
				d.answerAll(d.deliver(answer))
				selectionShown(t, []string{"the first failure", "the second failure"}[i], d.m)
				if mode == "OwnInFlight" && i == 0 && d.m.choice.name != "" {
					t.Fatalf("the typed open, the latest read, failed: chosen %q; want the choice ended", d.m.choice.name)
				}
			}
			if d.m.choice.name != "" || ids(d.m.results) != "[2]" || d.m.selectedResultID != 2 {
				t.Fatalf("both failed: chosen %q results %s selected %d; want the newest [2] selecting 2", d.m.choice.name, ids(d.m.results), d.m.selectedResultID)
			}
		})
	}
}

// Review 23's settle-harness schedule for finding P2 1: the operator opens
// summaries and a poll's snapshot applies, so the client's own read A is
// held; the operator opens summaries again, B held. The view is removed,
// a poll's snapshot lacking it applies, and A, read then, fails. The view
// is saved again and another poll's snapshot applies; settling delivers B,
// which succeeds. The harness's own record of the operator's successful
// open, not its model of the decision, expects summaries chosen and its
// rows shown.
func TestTheSettleHarnessKeepsAnOperatorOpenThatSucceedsAfterAnOlderReadFails(t *testing.T) {
	t.Parallel()
	h := settleHost()
	h.sequence, h.next = 3, 3
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "result 2"}, {ID: 1, Kind: "summary", Content: "result 1"}}
	r := newSettleRun(t, h, func(response) bool { return false })
	r.release(r.held("snapshot", false), nil)
	r.openView("summaries")
	r.release(r.held("open-view", false), nil)
	r.h.sequence++
	r.step("a cursor poll", r.poll(), "")
	r.release(r.held("snapshot", false), nil)
	r.openView("summaries")
	r.h.views = withoutSummaries()
	r.h.sequence++
	r.absences()
	r.step("a cursor poll", r.poll(), "")
	r.release(r.held("snapshot", false), nil)
	r.release(r.held("open-view", false), nil)
	r.h.views = openable()
	r.h.sequence++
	r.step("a cursor poll", r.poll(), "")
	r.release(r.held("snapshot", false), nil)
	r.settle(func(int) int { return 0 })
	if diff := r.differences(); diff != "" || r.operatorOpens != 1 {
		t.Fatalf("after settling (operator-open check applied %d times):\n%s\nschedule:\n%s", r.operatorOpens, diff, strings.Join(r.log, "\n"))
	}
}

// Review 23 finding P2 2's schedule, which the documentation now names: the
// view is open, a poll's snapshot at 4 applies and the client's own read A
// is held; at 5 the view is removed and a poll's snapshot lacking it
// applies while A is out. A poll is lost, the reconnection's recovery
// snapshot is rejected, and the store stays at 5. A's not-found answer then
// ends the choice: its notice replaces the rejection's, no more read of the
// view is sent, and five quiet polls change nothing.
func TestAViewReadThatEndsTheChoiceReplacesARejectedRecoveryNotice(t *testing.T) {
	t.Parallel()
	h := viewHost(2)
	h.sequence, h.next = 3, 3
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	d.answerAll(d.run(typed, cmd))
	h.sequence, h.next = 4, 4
	own := sentRequest(t, d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")), "open-view")
	h.sequence, h.next = 5, 5
	h.views = withoutSummaries()
	d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), ""))
	d.deliver(refused)
	recovery := sentRequest(t, d.deliver(h.poll(d.m)), "snapshot")
	d.answerAll(d.deliver(failedList(h.answer(recovery, ""), locked)))
	if d.m.choice.name != "summaries" || d.m.notice != locked.Error() {
		t.Fatalf("setup: chosen %q notice %q; want summaries and the rejection", d.m.choice.name, d.m.notice)
	}
	if sent := d.deliver(h.answer(own, "summaries")); len(rereads(sent)) != 0 {
		t.Fatalf("the read that ended the choice sent %d more reads of the view", len(rereads(sent)))
	}
	if d.m.choice.name != "" || d.m.choice.wanted || ids(d.m.results) != ids(h.results) || d.m.notice != viewGone("summaries") {
		t.Fatalf("the failed read: chosen %q wanted %t results %s notice %q; want the newest results and the view's notice", d.m.choice.name, d.m.choice.wanted, ids(d.m.results), d.m.notice)
	}
	selectionShown(t, "the failed read", d.m)
	d.cursorPolls(5)
	if d.m.notice != viewGone("summaries") || ids(d.m.results) != ids(h.results) {
		t.Fatalf("after five quiet polls: results %s notice %q", ids(d.m.results), d.m.notice)
	}
}
