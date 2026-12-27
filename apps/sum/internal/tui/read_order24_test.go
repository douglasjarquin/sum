package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 24's code findings: the TUI cannot know the
// order in which the host read a snapshot and the reads of a saved view
// that overlapped it, so neither a snapshot lacking the chosen view nor a
// read of it that overlapped another may end the choice. Only a read of the
// view that was alone, sent with no other read of a view unanswered and
// answered before another was sent, says the view is gone, and the client
// sends one such read of its own whenever an overlapping read was not
// found or a snapshot applied.

// keptView fails t unless the summaries view is chosen, unmarked, showing
// the host's rows of it, with no notice that it is gone.
func keptView(t *testing.T, when string, d *driven) {
	t.Helper()
	want := ids(d.h.viewed("summaries"))
	if d.m.choice.name != "summaries" || ids(d.m.results) != want || d.m.resultsFrom == nil || d.m.resultsFrom.Name != "summaries" || d.m.choice.stale || strings.Contains(d.m.notice, "is not saved") {
		t.Fatalf("%s: chosen %q results %s from %+v marked %t notice %q; want summaries %s, unmarked, no notice", when, d.m.choice.name, ids(d.m.results), d.m.resultsFrom, d.m.choice.stale, d.m.notice, want)
	}
	selectionShown(t, when, d.m)
}

// endedView fails t unless the choice of summaries ended with the newest
// results, newest, and the notice that the view is gone.
func endedView(t *testing.T, when string, d *driven, newest string) {
	t.Helper()
	if d.m.choice.name != "" || ids(d.m.results) != newest || d.m.resultsFrom != nil || d.m.notice != viewGone("summaries") {
		t.Fatalf("%s: chosen %q results %s from %+v notice %q; want the newest %s and the view's notice", when, d.m.choice.name, ids(d.m.results), d.m.resultsFrom, d.m.notice, newest)
	}
	selectionShown(t, when, d.m)
}

// answerHeld answers each of the client's own reads held, read now, and
// everything each sends.
func (d *driven) answerHeld(held []response) {
	for _, req := range held {
		d.answerAll(d.deliver(d.h.answer(req, "summaries")))
	}
}

// heldSnapshot is review 24 finding P2 1's schedule: the host is at 3 with
// summary 1 and note 2, and the operator opens summaries, answered. At 4 a
// poll's snapshot applies and the client's own read A is held. The
// operator types /view-open summaries again, B held. At 5 summaries is
// removed, A is read then, and a cursor poll's snapshot is read then too,
// lacking the view, but held. restore brings the view back before B is
// read: "poll" saves it at 6 and polls, so that snapshot waits behind the
// held one; "equal" replaces the store at 5 as it was before; "summary"
// saves it with a new summary 6. laterFirst delivers B before A's failure.
// The held snapshot is delivered last.
//
// Main applies 6 and then ignores 5, or applies 5 before B's success; the
// client keeps the view either way, as the host still saves it.
type heldSnapshot struct {
	restore    string
	laterFirst bool
}

func (s heldSnapshot) run(t *testing.T) {
	h := viewHost(2)
	h.sequence, h.next = 3, 3
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	d.answerAll(d.run(typed, cmd))
	h.sequence, h.next = 4, 4
	held := d.deliverAnswering(h.poll(d.m))
	typed, cmd = typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	h.sequence, h.next = 5, 5
	h.views = withoutSummaries()
	var failed []response
	for _, req := range held {
		failed = append(failed, h.answer(req, "summaries"))
	}
	held = nil
	late := h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")
	restore := func() {
		h.views = openable()
		switch s.restore {
		case "poll":
			h.sequence, h.next = 6, 6
			held = append(held, d.deliverAnswering(h.poll(d.m))...)
		case "equal":
			h.replace(5, false)
		case "summary":
			add(h, "summary")
		}
	}
	deliverAll := func(answers []response) {
		for _, answer := range answers {
			held = append(held, d.deliverAnswering(answer)...)
		}
	}
	if s.laterFirst {
		restore()
		deliverAll([]response{h.answer(open, "summaries")})
		deliverAll(failed)
	} else {
		deliverAll(failed)
		restore()
		deliverAll([]response{h.answer(open, "summaries")})
	}
	deliverAll([]response{late})
	d.answerHeld(held)
	keptView(t, "after the held snapshot", d)
	d.cursorPolls(5)
	keptView(t, "after five cursor polls", d)
}

// Review 24 finding P2 1: a snapshot lacking the view, read during a brief
// removal and delivered after the operator's open succeeded, never ends
// the choice; the client's own read after it keeps the view.
func TestAHeldSnapshotLackingAViewNeverEndsAnOpenThatSucceeded(t *testing.T) {
	t.Parallel()
	for _, restore := range []string{"poll", "equal", "summary"} {
		for _, laterFirst := range []bool{false, true} {
			s := heldSnapshot{restore: restore, laterFirst: laterFirst}
			t.Run(restore+map[bool]string{true: "/LaterFirst", false: "/OlderFirst"}[laterFirst], s.run)
		}
	}
}

// Review 24 finding P2 1's reduced schedule: at 3 the host shows summary 1
// and note 2 with only notes saved. The operator types /view-open
// summaries, B held. A poll reports an unrelated update at 4, and its
// snapshot is read then, without summaries, and held. Summaries is saved
// for the first time at 5, and a poll at 5 waits behind the held snapshot.
// B is read and delivered, a success; then the held snapshot, and the one
// it waited for. The client keeps the view the host saves.
func TestASnapshotReadBeforeAViewsFirstSaveNeverEndsItsOpen(t *testing.T) {
	t.Parallel()
	h := viewHost(2)
	h.sequence, h.next = 3, 3
	h.views = withoutSummaries()
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	h.sequence, h.next = 4, 4
	first := h.answer(sentRequest(t, d.deliver(h.poll(d.m)), "snapshot"), "")
	h.sequence, h.next = 5, 5
	h.views = openable()
	held := d.deliverAnswering(h.poll(d.m))
	held = append(held, d.deliverAnswering(h.answer(open, "summaries"))...)
	keptView(t, "the operator's open", d)
	held = append(held, d.deliverAnswering(first)...)
	d.answerHeld(held)
	keptView(t, "after the held snapshot", d)
	d.cursorPolls(5)
	keptView(t, "after five cursor polls", d)
}

// missingFirst is review 24 finding P2 2's schedule: the host is at 3 with
// summary 1 and note 2, and the operator types /view-open summaries, B
// held. At 4 summaries is removed and a poll's snapshot lacking it applies;
// every read of the view it sends is read then, failing (refused, when
// locked, with the database locked) and held. The view is saved again:
// restore "poll" at 5 with a poll whose snapshot applies, "equal" by
// replacing the store at 4 as it was before, with no poll. The held
// failures are delivered first, then the store restored, B read and
// delivered, a success, and every read sent since answered.
//
// The client sends no read of its own while B is out, so the schedule as
// reviewed sends none. ownOut is the form the client can take: summaries
// is first opened and answered, a poll's snapshot at 4 still listing it
// applies, and the client's own read C is held before the operator types
// B; the removal and the store then move to 5 and 6, and C, read after
// the removal, is the failure delivered first.
//
// Main sends no read of its own and keeps the view B showed; so does the
// client, as the host saves it.
type missingFirst struct {
	restore        string
	locked, ownOut bool
}

func (s missingFirst) run(t *testing.T) {
	h := viewHost(2)
	h.sequence, h.next = 3, 3
	d := drivenClient(t, h)
	var own []response
	if s.ownOut {
		typed, cmd := typeCommand(t, d.m, "/view-open summaries")
		d.answerAll(d.run(typed, cmd))
		h.sequence, h.next = 4, 4
		own = d.deliverAnswering(h.poll(d.m))
		if len(own) != 1 {
			t.Fatalf("the snapshot at 4 sent %d reads of the view; want the client's own read", len(own))
		}
		h.sequence, h.next = 5, 5
	}
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	open := sentRequest(t, d.run(typed, cmd), "open-view")
	h.sequence, h.next = h.sequence+1, h.next+1
	h.views = withoutSummaries()
	var failed []response
	if s.ownOut {
		// The snapshot lacking the view applies with C still out; then C
		// is read, after the removal.
		own = append(own, d.deliverAnswering(h.poll(d.m))...)
	} else {
		own = d.deliverAnswering(h.poll(d.m))
	}
	for _, req := range own {
		answer := h.answer(req, "summaries")
		if s.locked {
			answer = failedList(answer, locked)
		}
		failed = append(failed, answer)
	}
	var held []response
	for _, answer := range failed {
		held = append(held, d.deliverAnswering(answer)...)
	}
	h.views = openable()
	switch s.restore {
	case "poll":
		h.sequence, h.next = h.sequence+1, h.next+1
		held = append(held, d.deliverAnswering(h.poll(d.m))...)
	case "equal":
		h.replace(h.sequence, false)
	}
	held = append(held, d.deliverAnswering(h.answer(open, "summaries"))...)
	d.answerHeld(held)
	keptView(t, "after the operator's open", d)
	d.cursorPolls(5)
	keptView(t, "after five cursor polls", d)
}

// Review 24 finding P2 2: a failed read of the view sent after the
// operator's open, answered first, never cancels that open's success.
func TestAnOverlappingFailedReadNeverCancelsAnOpenThatSucceeded(t *testing.T) {
	t.Parallel()
	for _, ownOut := range []bool{false, true} {
		for _, restore := range []string{"poll", "equal"} {
			for _, isLocked := range []bool{false, true} {
				s := missingFirst{restore: restore, locked: isLocked, ownOut: ownOut}
				t.Run(map[bool]string{true: "OwnOut/"}[ownOut]+restore+map[bool]string{true: "/Locked", false: "/NotFound"}[isLocked], s.run)
			}
		}
	}
}

// removal is a genuine removal of the chosen view. The host is at 3 with
// summary 1 and note 2, summaries chosen and shown. With overlap, the
// client's own read A, sent when a poll's snapshot at 4 applied, is held
// and the operator types /view-open summaries again, B held. At 5
// summaries is removed and a cursor poll's snapshot lacking it applies.
// Every held read is read then, not found, and bFirst delivers B before A.
// quiet takes no poll after the removal, so no snapshot applies while A
// and B are out: their failures alone want the read that decides. Then
// every read sent since is answered, read when sent.
//
// A snapshot never ends the choice, and a failed read that overlapped
// another never does; the one read the client sends alone after them is
// not found, and that ends the choice with the newest results and the
// notice, sending no more reads of the view.
type removal struct {
	overlap, bFirst, quiet bool
}

func (s removal) run(t *testing.T) {
	h := viewHost(2)
	h.sequence, h.next = 3, 3
	d := drivenClient(t, h)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	d.answerAll(d.run(typed, cmd))
	var held []response
	if s.overlap {
		h.sequence, h.next = 4, 4
		held = d.deliverAnswering(h.poll(d.m))
		typed, cmd = typeCommand(t, d.m, "/view-open summaries")
		held = append(held, sentRequest(t, d.run(typed, cmd), "open-view"))
		if s.bFirst {
			held[0], held[1] = held[1], held[0]
		}
	}
	// The newest results the client received: the snapshot's after the
	// removal, or, with none, the last before it.
	newest := ids(h.snapshot().Results)
	add(h, "note")
	h.views = withoutSummaries()
	if !s.quiet {
		newest = ids(h.snapshot().Results)
		held = append(held, d.deliverAnswering(h.poll(d.m))...)
	}
	if d.m.choice.name != "summaries" {
		t.Fatalf("the snapshot lacking the view: chosen %q notice %q; want the choice kept until a read of it alone says it is gone", d.m.choice.name, d.m.notice)
	}
	var answers []response
	for _, req := range held {
		answers = append(answers, h.answer(req, "summaries"))
	}
	var more []response
	for _, answer := range answers {
		more = append(more, d.deliverAnswering(answer)...)
		if s.overlap && d.m.choice.name != "summaries" {
			t.Fatalf("a failed read that overlapped another: chosen %q notice %q; want the choice kept", d.m.choice.name, d.m.notice)
		}
	}
	if s.overlap {
		// The reads that overlapped want the one read alone.
		if len(more) != 1 {
			t.Fatalf("the reads that overlapped: %d more reads of the view, want the one read alone", len(more))
		}
		more = d.deliverAnswering(h.answer(more[0], "summaries"))
	}
	if len(more) != 0 {
		t.Fatalf("the read alone sent %d more reads of the view", len(more))
	}
	endedView(t, "the read alone, not found", d, newest)
	// With no snapshot before, the polls take one, which shows the newest
	// results and, as any answer does, clears the notice.
	if d.cursorPolls(5); d.m.choice.name != "" || ids(d.m.results) != ids(h.snapshot().Results) || !s.quiet && d.m.notice != viewGone("summaries") {
		t.Fatalf("after five cursor polls: chosen %q results %s notice %q; want the newest %s", d.m.choice.name, ids(d.m.results), d.m.notice, ids(h.snapshot().Results))
	}
}

// A genuine removal ends the choice, with the notice, after the one read
// the client sends alone, whether reads of the view were outstanding when
// the snapshot lacking it applied or not, or no snapshot applied at all
// while they were, in either answer order.
func TestARemovedViewEndsAfterTheOneReadAlone(t *testing.T) {
	t.Parallel()
	for _, s := range []removal{{}, {overlap: true}, {overlap: true, bFirst: true}, {overlap: true, quiet: true}, {overlap: true, bFirst: true, quiet: true}} {
		name := "Idle"
		if s.overlap {
			name = map[bool]string{true: "Overlap/OperatorFirst", false: "Overlap/OwnFirst"}[s.bFirst] + map[bool]string{true: "/NoSnapshot"}[s.quiet]
		}
		t.Run(name, s.run)
	}
}

// A typed open of a view the host never saved is alone, so its failure
// ends the choice at once, with the newest results and the notice, which
// says it is not saved, true of a view never saved as of one removed.
func TestATypedOpenOfAnUnsavedViewEndsTheChoice(t *testing.T) {
	t.Parallel()
	h := viewHost(2)
	h.views = withoutSummaries()
	d := drivenClient(t, h)
	newest := ids(d.m.results)
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	if sent := d.deliverAnswering(h.answer(sentRequest(t, d.run(typed, cmd), "open-view"), "summaries")); len(sent) != 0 {
		t.Fatalf("the typed open alone sent %d more reads of the view", len(sent))
	}
	endedView(t, "the typed open, not found", d, newest)
}

// Review 24 finding P2 1's reduced schedule through the settle harness,
// snapshots read when sent and the operator's open when delivered: the
// summaries view is saved for the first time after the snapshot a poll
// takes was read, and that snapshot is delivered after the open succeeded.
// The harness's record of the operator's intent, not its model of the
// client's rule, expects the view chosen with the host's rows.
func TestTheSettleHarnessKeepsAnOpenAcrossASnapshotReadBeforeTheFirstSave(t *testing.T) {
	t.Parallel()
	h := settleHost()
	h.sequence, h.next = 3, 3
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "result 2"}, {ID: 1, Kind: "summary", Content: "result 1"}}
	h.views = withoutSummaries()
	r := newSettleRun(t, h, func(req response) bool { return req.command == "snapshot" })
	r.release(r.held("snapshot", false), nil)
	r.openView("summaries")
	r.h.sequence++
	r.absences()
	r.step("a cursor poll", r.poll(), "")
	r.h.views = openable()
	r.h.sequence++
	r.absences()
	r.step("a cursor poll", r.poll(), "")
	r.release(r.held("open-view", false), nil)
	r.release(r.held("snapshot", false), nil)
	r.settle(func(int) int { return 0 })
	if diff := r.differences(); diff != "" || r.operatorOpens != 1 {
		t.Fatalf("after settling (operator-open check applied %d times):\n%s\nschedule:\n%s", r.operatorOpens, diff, strings.Join(r.log, "\n"))
	}
}

// Review 24 finding P2 2 through the settle harness: the operator's open is
// held unread, the view is removed and a poll's snapshot lacking it applies;
// any read of the view the client sends is read then, not found. The view
// is saved again, a poll's snapshot applies, and the operator's open is
// read and delivered, a success, after those failures. The harness's
// record of the operator's intent expects the view chosen with the host's
// rows.
func TestTheSettleHarnessKeepsAnOpenAnOverlappingFailedReadFollowed(t *testing.T) {
	t.Parallel()
	h := settleHost()
	h.sequence, h.next = 3, 3
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "result 2"}, {ID: 1, Kind: "summary", Content: "result 1"}}
	r := newSettleRun(t, h, func(req response) bool { return req.command == "snapshot" || req.own })
	r.release(r.held("snapshot", false), nil)
	r.openView("summaries")
	r.h.views = withoutSummaries()
	r.h.sequence++
	r.absences()
	r.step("a cursor poll", r.poll(), "")
	r.release(r.held("snapshot", false), nil)
	r.h.views = openable()
	r.h.sequence++
	r.absences()
	for slices.ContainsFunc(r.pending, func(p held) bool { return p.req.own }) {
		r.release(slices.IndexFunc(r.pending, func(p held) bool { return p.req.own }), nil)
	}
	r.step("a cursor poll", r.poll(), "")
	r.release(r.held("snapshot", false), nil)
	r.release(r.held("open-view", false), nil)
	r.settle(func(int) int { return 0 })
	if diff := r.differences(); diff != "" || r.operatorOpens != 1 {
		t.Fatalf("after settling (operator-open check applied %d times):\n%s\nschedule:\n%s", r.operatorOpens, diff, strings.Join(r.log, "\n"))
	}
}

// Review 24 finding P2 3's schedule: the store is replaced, empty, at 0
// below the client's 1, and the resynchronization snapshot is rejected; the
// store advances to 1, a poll reports it, and that snapshot is rejected
// too; the store is replaced, empty, at 0 again, and the poll from 0 finds
// no update below the 1 the client learned, which tells it of the new store,
// and the snapshot it sends is rejected. Nothing asks again, so settling
// must take the operator's Ctrl+R and compare the client with the host.
func TestTheSettleHarnessRefreshesAfterAnEmptyPollTellsOfAReplacement(t *testing.T) {
	t.Parallel()
	h := settleHost()
	r := newSettleRun(t, h, func(response) bool { return false })
	r.release(r.held("snapshot", false), nil)
	empty := func() {
		r.h.replace(0, false)
		r.h.routines, r.h.results = []store.RoutineView{}, []store.Result{}
		r.absences()
		r.log = append(r.log, "the store replaced at 0, empty")
	}
	rejectSnapshot := func() {
		r.release(r.held("snapshot", false), locked)
	}
	empty()
	r.step("a cursor poll", r.poll(), "")
	rejectSnapshot()
	r.h.sequence, r.h.next = 1, 1
	r.log = append(r.log, "the store advanced to 1")
	r.step("a cursor poll", r.poll(), "")
	rejectSnapshot()
	empty()
	r.step("a cursor poll", r.poll(), "")
	rejectSnapshot()
	r.settle(func(int) int { return 0 })
	if diff := r.differences(); diff != "" || r.refreshed != 1 || r.seen != r.h.history || r.toldIn != r.h.history {
		t.Fatalf("after settling: refreshed %d, seen store %d, told of %d, host store %d:\n%s\nschedule:\n%s", r.refreshed, r.seen, r.toldIn, r.h.history, diff, strings.Join(r.log, "\n"))
	}
	if len(r.m.routines) != 0 {
		t.Fatalf("after settling: the client shows %d routines of the empty store", len(r.m.routines))
	}
}
