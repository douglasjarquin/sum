package tui

import (
	"errors"
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// These tests follow review 25's findings: the notice a read of the chosen
// view writes when it ends the choice is the operator's piece a waited read
// keeps, whichever read ended it; and a not-found answer to an older read
// of the chosen view that overlapped a later one replaces no rows itself,
// but asks for the one read alone, whose answer can mark the rows.

// clockedDriven is drivenClient with the client's clock at *now.
func clockedDriven(t *testing.T, h *storeHost, now *time.Time) *driven {
	t.Helper()
	d := &driven{t: t, h: h, m: readsClient()}
	d.m.socket, d.m.width, d.m.clock = "", 100, func() time.Time { return *now }
	next, cmd := d.m.snapshot()
	d.answerAll(d.run(next, cmd))
	return d
}

// refresh presses Ctrl+R and returns what the client sends.
func (d *driven) refresh() []response {
	return d.deliver(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
}

// unreachable is the answer of a request that could not reach the host.
var unreachable = errors.New("dial unix host.sock: connect: connection refused")

// waitedEnd is review 25 finding P2 1: summaries is chosen and the
// client's own read of it is out alone when an overdue background read is
// in flight and the operator presses Ctrl+R, so the snapshot waits. The
// view is removed and its read, not found, ends the choice with the notice;
// then the background read is answered, the snapshot is sent and answered
// with answer: a success, a rejection (locked), or a loss. The snapshot was
// asked for before the notice was written and sent after it, so it keeps
// the notice, as main's, sent when asked, came before it; only a loss,
// the latest news, replaces it.
//
// sustained is the reviewer's TestReview25Wait: the background read is the
// inspection of cn_a, wanted when the first snapshot after it applied and
// overdue after fifteen further Ctrl+R refreshes four seconds apart, each
// queued before the previous snapshot was answered, with the client's own
// read of the view each sends answered. Otherwise it is an idle
// connection list overdue at the poll that sends it.
type waitedEnd struct {
	sustained bool
	answer    string
}

func (s waitedEnd) run(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := viewHost(2)
	d := clockedDriven(t, h, &now)
	var background, own response
	if s.sustained {
		d.answerAll(d.run(d.m.inspectSelectedConnection()))
		// On Thread, Ctrl+R reads only the snapshot.
		d.answerAll(d.run(d.m.gotoSurface("Thread")))
		typed, cmd := typeCommand(t, d.m, "/view-open summaries")
		d.answerAll(d.run(typed, cmd))
		current := sentRequest(t, d.refresh(), "snapshot")
		for range 15 {
			now = now.Add(4 * time.Second)
			d.refresh()
			// The queued snapshot is sent at this answer, and held.
			sent := d.deliver(h.answer(current, ""))
			current = sentRequest(t, sent, "snapshot")
			for _, req := range sent {
				if req.own {
					d.answerAll(d.deliver(h.answer(req, "summaries")))
				}
			}
		}
		now = now.Add(4 * time.Second)
		h.views = withoutSummaries()
		h.sequence, h.next = h.sequence+1, h.next+1
		sent := d.deliver(h.answer(current, ""))
		background, own = sentRequest(t, sent, "inspect-connection"), sentRequest(t, sent, "open-view")
	} else {
		typed, cmd := typeCommand(t, d.m, "/view-open summaries")
		d.answerAll(d.run(typed, cmd))
		add(h, "note")
		owns := d.deliverAnswering(h.poll(d.m))
		if len(owns) != 1 {
			t.Fatalf("setup: the snapshot sent %d reads of the view; want the client's own", len(owns))
		}
		own = owns[0]
		now = now.Add(idleRefreshInterval)
		background = sentRequest(t, d.deliver(h.poll(d.m)), "list-connections")
		h.views = withoutSummaries()
	}
	if !own.own || !d.m.reads.inFlight || d.m.reads.inFlightOrigin != readBackground {
		t.Fatalf("setup: own read %t, background read in flight %t (origin %d)", own.own, d.m.reads.inFlight, d.m.reads.inFlightOrigin)
	}
	if sent := d.refresh(); slices.ContainsFunc(sent, func(req response) bool { return req.command == "snapshot" }) || !d.m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the snapshot Ctrl+R asked for did not wait (reads %+v)", d.m.reads)
	}
	newest := ids(d.m.choice.newest)
	if more := d.deliverAnswering(h.answer(own, "summaries")); len(more) != 0 {
		t.Fatalf("the read alone, not found, sent %d more reads of the view", len(more))
	}
	endedView(t, "the client's own read alone, not found", d, newest)
	// Overdue background reads, the inspection's grant list with it, go
	// first; then the snapshot is sent.
	sent := d.deliver(h.answer(background, ""))
	for range 4 {
		if slices.ContainsFunc(sent, func(req response) bool { return req.command == "snapshot" }) {
			break
		}
		if len(sent) != 1 || sent[0].readToken == 0 {
			t.Fatalf("setup: after the background read the client sent %+v; want the next connection read", sent)
		}
		sent = d.deliver(h.answer(sent[0], ""))
	}
	waited := sentRequest(t, sent, "snapshot")
	answer := h.answer(waited, "")
	want := viewGone("summaries")
	switch s.answer {
	case "Rejected":
		answer = failedList(answer, locked)
	case "Lost":
		answer, want = failedList(answer, unreachable), unreachable.Error()
	}
	follow := d.deliver(answer)
	if d.m.notice != want {
		t.Fatalf("the waited snapshot answered %s: notice %q, want %q", s.answer, d.m.notice, want)
	}
	if d.m.choice.name != "" || d.m.reads.confirm {
		t.Fatalf("the waited snapshot answered %s: chosen %q, confirmation owed %t; want the newest results and no confirmation", s.answer, d.m.choice.name, d.m.reads.confirm)
	}
	if s.answer != "Succeeded" {
		return
	}
	d.answerAll(follow)
	if d.cursorPolls(5); d.m.choice.name != "" || ids(d.m.results) != ids(h.snapshot().Results) || d.m.notice != want {
		t.Fatalf("after five quiet polls: chosen %q results %s notice %q; want the newest %s and %q", d.m.choice.name, ids(d.m.results), d.m.notice, ids(h.snapshot().Results), want)
	}
}

// Review 25 finding P2 1: the notice of a choice the client's own read
// ended is kept by a snapshot asked for before it and sent after it, unless
// that snapshot lost the host, under sustained refreshes and with an idle
// list.
func TestAWaitedSnapshotKeepsTheNoticeOfAChoiceTheClientsReadEnded(t *testing.T) {
	t.Parallel()
	for _, sustained := range []bool{true, false} {
		for _, answer := range []string{"Succeeded", "Rejected", "Lost"} {
			s := waitedEnd{sustained: sustained, answer: answer}
			t.Run(map[bool]string{true: "Sustained/", false: "IdleList/"}[sustained]+answer, s.run)
		}
	}
}

// The client's own read that ends the choice records the notice it writes,
// once, and no list or results piece, so a snapshot in flight owes no
// confirmation for it; the operator's typed open that ends it records the
// notice once too, through the answer.
func TestAReadThatEndsTheChoiceRecordsTheNoticeOnce(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{true, false} {
		t.Run(map[bool]string{true: "Own", false: "Typed"}[own], func(t *testing.T) {
			h := viewHost(2)
			d := drivenClient(t, h)
			typed, cmd := typeCommand(t, d.m, "/view-open summaries")
			d.answerAll(d.run(typed, cmd))
			var read response
			if own {
				add(h, "note")
				owns := d.deliverAnswering(h.poll(d.m))
				if len(owns) != 1 {
					t.Fatalf("setup: the snapshot sent %d reads of the view; want the client's own", len(owns))
				}
				read = owns[0]
			} else {
				typed, cmd := typeCommand(t, d.m, "/view-open summaries")
				read = sentRequest(t, d.run(typed, cmd), "open-view")
			}
			h.views = withoutSummaries()
			before := d.m.written.count
			d.deliver(h.answer(read, "summaries"))
			if d.m.choice.name != "" || d.m.notice != viewGone("summaries") {
				t.Fatalf("setup: chosen %q notice %q; want the choice ended", d.m.choice.name, d.m.notice)
			}
			writes := d.m.written.between(before, d.m.written.count)
			if len(writes) != 1 || writes[0].piece != pieceNotice || d.m.written.owesSnapshot(before) {
				t.Fatalf("the read that ended the choice recorded %+v (owes a confirmation %t); want the notice once", writes, d.m.written.owesSnapshot(before))
			}
		})
	}
}
