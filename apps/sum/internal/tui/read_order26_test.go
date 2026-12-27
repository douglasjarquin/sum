package tui

import (
	"slices"
	"testing"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 26's findings, both statements the code does
// not keep: a waited read keeps the notice field as it stands at delivery
// once any answer wrote it while the read waited, whoever wrote the value
// now in it, so a message the client shows on its own after that write
// stays too and can hide a rejection; and a recovery snapshot's first ask
// bounds only the snapshot a poll asks for again on its behalf, not one a
// poll takes for an update it reports.

// Review 26 finding P2 1: an answer wrote the notice while a snapshot
// waited, and the client then showed a message of its own. The snapshot's
// answer keeps the field, so the message stays through a success and over a
// rejection; a loss replaces it.
//
// Sustained and IdleList are round 25's schedules with /view-unknown typed
// after the client's own read ended the choice. Memory is the example the
// docs give: Memory is opened and its empty list answered, which records a
// notice write, then the operator inspects with no memory focused.
func TestAWaitedSnapshotKeepsALocalMessageAfterARecordedNoticeWrite(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"Succeeded", "Rejected", "Lost"} {
		for _, sustained := range []bool{true, false} {
			s := waitedEnd{sustained: sustained, local: true, answer: answer}
			t.Run(map[bool]string{true: "Sustained/", false: "IdleList/"}[sustained]+answer, s.run)
		}
		t.Run("Memory/"+answer, func(t *testing.T) { waitedMemoryMessage(t, answer) })
	}
}

// waitedMemoryMessage runs the Memory schedule with the snapshot answered
// with answer.
func waitedMemoryMessage(t *testing.T, answer string) {
	now := time.Unix(1_800_000_000, 0)
	h := viewHost(2)
	d := clockedDriven(t, h, &now)
	now = now.Add(idleRefreshInterval)
	background := sentRequest(t, d.deliver(h.poll(d.m)), "list-connections")
	if sent := d.refresh(); slices.ContainsFunc(sent, func(req response) bool { return req.command == "snapshot" }) {
		t.Fatalf("setup: the snapshot Ctrl+R asked for was sent at once")
	}
	before := d.m.written.count
	d.answerAll(d.run(d.m.gotoSurface("Memory")))
	writes := d.m.written.between(before, d.m.written.count)
	if !slices.ContainsFunc(writes, func(write pieceWrite) bool { return write.piece == pieceNotice }) || d.m.notice != "" {
		t.Fatalf("setup: the Memory answer recorded %+v, notice %q; want a notice write that emptied it", writes, d.m.notice)
	}
	const message = "No memory is focused"
	if d.run(d.m.inspectSelectedMemory()); d.m.notice != message {
		t.Fatalf("setup: notice %q; want the client's own message", d.m.notice)
	}
	waited := d.untilSnapshot(d.deliver(h.answer(background, "")))
	reply, want := h.answer(waited, ""), message
	switch answer {
	case "Rejected":
		reply = failedList(reply, locked)
	case "Lost":
		reply, want = failedList(reply, unreachable), unreachable.Error()
	}
	follow := d.deliver(reply)
	if d.m.notice != want {
		t.Fatalf("the waited snapshot answered %s: notice %q, want %q", answer, d.m.notice, want)
	}
	if answer != "Succeeded" {
		return
	}
	d.answerAll(follow)
	if d.cursorPolls(5); d.m.notice != want {
		t.Fatalf("after five quiet polls: notice %q, want %q", d.m.notice, want)
	}
}

// Review 26 finding P2 2: a recovery snapshot the poll asked for waits
// behind Thread's snapshot; the operator opens Tasks, which shows Waiting 1
// and Backlog 2, and focuses Backlog; a loss drops the recovery unsent; the
// old snapshot is delivered. The recovery is owed with the slot free.
//
// Quiet: the store is replaced at the same sequence with only task 1, and
// the next poll, reporting no update, asks for the owed recovery on its own
// behalf, so the snapshot keeps what was written since the first ask: the
// focused group stays Backlog.
//
// Update: the store advances with only task 1, and the next poll reports
// the update, so it takes an ordinary snapshot, whose window starts at that
// poll; the group the operator focused before it is not kept, and on a
// narrow terminal the selection's group, Waiting, is focused, as on main.
// At 120 columns or more the group is not derived from the selection, so
// Backlog stays either way.
//
// Refresh: the store advances as in Update, and the operator presses
// Ctrl+R before any poll, its board read refused: that snapshot too counts
// from its own ask and pays the debt, so Waiting is focused on a narrow
// terminal.
func TestAnUpdatePollTakesAnOrdinarySnapshotNotTheRecoverysFirstAsk(t *testing.T) {
	t.Parallel()
	for _, s := range []struct {
		name            string
		update, refresh bool
		width           int
		group           string
	}{
		{"Quiet", false, false, 100, store.GroupBacklog},
		{"Update", true, false, 100, store.GroupWaiting},
		{"UpdateWide", true, false, 120, store.GroupBacklog},
		{"Refresh", true, true, 100, store.GroupWaiting},
	} {
		t.Run(s.name, func(t *testing.T) {
			h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			h.tasks = []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}, {ID: 2, Title: "task 2", Lifecycle: "open", Group: store.GroupBacklog}}
			d := drivenClient(t, h)
			d.m.width = s.width
			snapshot := h.answer(heldThread(t, d, ""), "")
			d.answerAll(d.deliver(refused))
			if sent := d.deliver(h.poll(d.m)); len(sent) != 0 || !d.m.reads.owed {
				t.Fatalf("setup: the recovery snapshot did not wait (sent %d, owed %t)", len(sent), d.m.reads.owed)
			}
			d.answerAll(d.run(d.m.gotoSurface("Tasks")))
			d.deliver(runeKey('l'))
			if d.m.taskGroup != store.GroupBacklog {
				t.Fatalf("setup: group %s", d.m.taskGroup)
			}
			d.answerAll(d.deliver(refused))
			d.answerAll(d.deliver(snapshot))
			if !d.m.reads.owed || d.m.reads.inFlight {
				t.Fatalf("setup: after the discarded snapshot owed %t in flight %t", d.m.reads.owed, d.m.reads.inFlight)
			}
			if s.update {
				h.sequence++
			} else {
				h.replace(1, false)
			}
			h.tasks = h.tasks[:1]
			if s.refresh {
				// The board read Ctrl+R also sends is refused, so it
				// reconciles nothing and the snapshot alone decides.
				for _, req := range d.refresh() {
					if req.command == "board" {
						d.answerAll(d.deliver(failedList(h.answer(req, ""), locked)))
					} else {
						d.answerAll([]response{req})
					}
				}
			}
			d.cursorPolls(5)
			if d.m.reads.owed || d.m.taskGroup != s.group || sortedTasks(d.m.board)[0] != "1:waiting" || len(d.m.board.Backlog) != 0 {
				t.Fatalf("after five polls: owed %t group %s tasks %v; want %s focused over task 1 alone", d.m.reads.owed, d.m.taskGroup, sortedTasks(d.m.board), s.group)
			}
		})
	}
}
