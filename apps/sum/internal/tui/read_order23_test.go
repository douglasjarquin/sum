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
// are outstanding: the client's own read A, sent when a poll's snapshot at
// 4 applied, and the operator's open B, typed again after it. The host is
// at 3 with summary 1 and notes 2 and 3; at 5 the view is removed and a
// cursor poll applies a snapshot lacking it, which sends no read while A
// and B are out.
//
// aFails reads A while the view is removed, so it is not found, and bFails
// B; otherwise each is read after the view is saved again. aFirst delivers
// A before B. lastLocked rejects the one read the client then sends alone.
//
// Neither A nor B was alone, so neither ends the choice, whatever it
// answers, and once both are answered the client sends exactly one read of
// its own, alone: read once the view is saved again, it keeps the view,
// showing its rows, marked only when it was rejected.
type pairedReads struct {
	aFails, bFails, aFirst, lastLocked bool
}

func (s pairedReads) run(t *testing.T) {
	h := viewHost(3)
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	d.answerAll(d.run(typed, cmd))
	add(h, "note")
	own := sentRequest(t, d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")), "open-view")
	typed, cmd = typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	add(h, "note")
	h.views = withoutSummaries()
	if sent := d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")); len(rereads(sent)) != 0 || d.m.choice.name != "summaries" {
		t.Fatalf("setup: chosen %q, %d reads of the view sent while two are out", d.m.choice.name, len(rereads(sent)))
	}
	read := func(req response, fails bool) response {
		h.views = map[bool][]store.View{true: withoutSummaries(), false: openable()}[fails]
		return h.answer(req, "summaries")
	}
	answers := []response{read(open, s.bFails), read(own, s.aFails)}
	if s.aFirst {
		answers[0], answers[1] = answers[1], answers[0]
	}
	h.views = openable()
	var more []response
	for i, answer := range answers {
		more = append(more, d.deliverAnswering(answer)...)
		selectionShown(t, []string{"the first answer", "the second answer"}[i], d.m)
		if d.m.choice.name != "summaries" || strings.Contains(d.m.notice, "no longer saved") {
			t.Fatalf("answer %d of two that overlapped: chosen %q notice %q; want summaries kept", i+1, d.m.choice.name, d.m.notice)
		}
	}
	if len(more) != 1 || !more[0].own {
		t.Fatalf("both answered: %d more reads of the view, want the client's one read alone", len(more))
	}
	last := h.answer(more[0], "summaries")
	if s.lastLocked {
		last = failedList(last, locked)
	}
	if sent := d.deliverAnswering(last); len(sent) != 0 {
		t.Fatalf("the read alone sent %d more reads of the view", len(sent))
	}
	if d.m.choice.name != "summaries" || ids(d.m.results) != "[1]" || d.m.resultsFrom == nil || strings.Contains(d.m.notice, "no longer saved") {
		t.Fatalf("the read alone: chosen %q results %s from %+v notice %q; want summaries [1]", d.m.choice.name, ids(d.m.results), d.m.resultsFrom, d.m.notice)
	}
	if d.m.choice.stale != s.lastLocked {
		t.Fatalf("the read alone: marked %t, want %t", d.m.choice.stale, s.lastLocked)
	}
	selectionShown(t, "the read alone", d.m)
}

// Review 23 finding P2 1's neighbors, as review 24 finding P2 2 asks: two
// reads of the view outstanding, each failing or succeeding, in both
// answer orders, then the one read alone accepted or rejected.
func TestAnyReadOfTheChoiceSucceedingKeepsAViewASnapshotLacked(t *testing.T) {
	t.Parallel()
	for _, aFails := range []bool{false, true} {
		for _, bFails := range []bool{false, true} {
			for _, aFirst := range []bool{false, true} {
				for _, lastLocked := range []bool{false, true} {
					s := pairedReads{aFails: aFails, bFails: bFails, aFirst: aFirst, lastLocked: lastLocked}
					name := map[bool]string{true: "OwnFails", false: "OwnSucceeds"}[aFails] + map[bool]string{true: "/OperatorFails", false: "/OperatorSucceeds"}[bFails] + map[bool]string{true: "/OwnFirst", false: "/OperatorFirst"}[aFirst] + map[bool]string{true: "/AloneRejected", false: "/AloneAccepted"}[lastLocked]
					t.Run(name, s.run)
				}
			}
		}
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

// Review 23 finding P2 3, under review 24's rule: the newest results show
// with summary 1 selected, the operator types /view-open summaries, held,
// and the store is replaced at 4 without the view and with only note 2; the
// snapshot a poll takes lacks the view and sends no read while the open is
// out. The read that ends the choice is the one alone, and the selection
// follows the newest [2] it shows: after every answer, the selected result
// is shown, and exactly one answer ends the choice.
//
// Typed: the operator's open was alone, so its failure ends the choice, on
// the typed answer's path. OwnInFlight: the view is chosen and shown
// already, summary 1 selected, with the client's own read in flight when
// the operator types /view-open summaries again; neither of those two was
// alone, so their failures, in either order, end nothing, and the client's
// one read alone after them ends the choice on its own read's path.
func TestAFailedTypedOpenThatEndsTheChoiceKeepsTheSelectionShown(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"Typed", "OwnInFlight/TypedFirst", "OwnInFlight/OwnFirst"} {
		t.Run(mode, func(t *testing.T) {
			h := viewHost(2)
			h.sequence, h.next = 3, 3
			d := drivenClient(t, h)
			var held []response
			if mode != "Typed" {
				typed, cmd := typeCommand(t, d.m, "/view-open summaries")
				d.answerAll(d.run(typed, cmd))
				h.sequence, h.next = 4, 4
				held = rereads(d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")))
			}
			d.m.selectedResultID = 1
			typed, cmd := typeCommand(t, d.m, "/view-open summaries")
			held = append([]response{sentRequest(t, d.run(typed, cmd), "open-view")}, held...)
			h.replace(h.sequence+1, false)
			h.results = slices.DeleteFunc(slices.Clone(h.results), func(result store.Result) bool { return result.ID != 2 })
			h.views = withoutSummaries()
			if sent := rereads(d.deliver(h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), ""))); len(sent) != 0 {
				t.Fatalf("setup: the snapshot sent %d reads of the view while one is out", len(sent))
			}
			selectionShown(t, "the snapshot", d.m)
			if mode == "OwnInFlight/OwnFirst" {
				held[0], held[1] = held[1], held[0]
			}
			ended := 0
			for len(held) > 0 {
				chosen := d.m.choice.name
				held = append(held[1:], rereads(d.deliver(h.answer(held[0], "summaries")))...)
				selectionShown(t, "a failure", d.m)
				if chosen != "" && d.m.choice.name == "" {
					ended++
				}
			}
			if ended != 1 || d.m.choice.name != "" || ids(d.m.results) != "[2]" || d.m.selectedResultID != 2 || d.m.notice != viewGone("summaries") {
				t.Fatalf("every read failed: ended %d times, chosen %q results %s selected %d notice %q; want it ended once, the newest [2] selecting 2", ended, d.m.choice.name, ids(d.m.results), d.m.selectedResultID, d.m.notice)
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
