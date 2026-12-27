package tui

import (
	"fmt"
	"slices"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 15's first finding and its neighbors: a store
// sequence is comparable only within one store history, and a
// resynchronization starts a new one, so an answer read from the replaced
// store never stays over a snapshot of the new one.

// historySchedule is one schedule of the finding: an answer read from the
// store at sequence 10, delivered after the host replaced its store and
// told the client to resynchronize, while the snapshot that asks for waits
// behind the list opening Connections.
type historySchedule struct {
	name string
	// kind is Results, Tasks or Routines: for Routines the old answer is a
	// routine inspection and the Routines list is read fresh from the new
	// store before it is delivered.
	kind string
	// replacement is the sequence of the new store.
	replacement int64
	// rebuild takes a poll from the new store's start before the old
	// answer arrives, so the client knows the new store's sequence again.
	rebuild bool
	// twice replaces the store a second time, with a gap in its updates so
	// the poll from the new start finds out, before the client polls from
	// the new start; a poll then cannot rebuild the client's sequence.
	twice bool
	// fresh reads the surface again from the new store after the old answer
	// arrives, at a newer store than the snapshot, which then reads it.
	fresh bool
}

// shown is what the client shows of the schedule's kind.
func (s historySchedule) shown(m model) string {
	return keptSchedule{kind: s.kind}.shown(m)
}

// store sets h's lists to one entry of the schedule's kind at id: for the
// old store rt_a active, for the new one rt_a paused.
func (s historySchedule) store(h *storeHost, id int64, state string) {
	h.results = []store.Result{{ID: id, Kind: "note", Content: fmt.Sprint("result ", id)}}
	h.tasks = []store.WorkTask{{ID: id, Title: fmt.Sprint("task ", id), Lifecycle: "open", Group: store.GroupWaiting}}
	h.routines = []store.RoutineView{routineView("rt_a", state)}
	if id == 0 {
		h.results, h.tasks = []store.Result{}, []store.WorkTask{}
	}
}

func (s historySchedule) run(t *testing.T) {
	h := &storeHost{sequence: 10, next: 10, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	s.store(h, 10, "active")
	d := drivenClient(t, h)
	// 1. Read the surface from the store at 10 and hold the answer.
	old := keptSchedule{kind: s.kind}.old(d)
	// 2. Open Connections, answer the provider questions, hold the list.
	sent := d.run(d.m.gotoSurface("Connections"))
	d.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
	list := sentRequest(t, sent, "list-connections")
	// 3. Replace the store; the poll from 10, above the new store's
	// sequence, is told to resynchronize, and its snapshot waits behind the
	// list.
	resynchronize := func(sequence int64, gapped bool) {
		t.Helper()
		h.replace(sequence, gapped)
		s.store(h, sequence, "paused")
		if sent := d.deliver(h.poll(d.m)); len(sent) != 0 || !d.m.reads.wanted[readSnapshot] || d.m.sequence != 0 || d.m.known != 0 {
			t.Fatalf("setup: the resynchronization: sent %d, sequence %d known %d (reads %+v)", len(sent), d.m.sequence, d.m.known, d.m.reads)
		}
	}
	if s.twice {
		resynchronize(5, false)
	}
	resynchronize(s.replacement, s.twice)
	// 4. A poll from the new store's start before the old answer arrives.
	if s.rebuild {
		if d.deliver(h.poll(d.m)); d.m.known != s.replacement {
			t.Fatalf("setup: the poll from the start: known %d, want %d", d.m.known, s.replacement)
		}
	}
	// For Routines, the Routines list is read fresh from the new store.
	if s.kind == "Routines" {
		if d.answerAll(d.run(d.m.gotoSurface("Routines"))); s.shown(d.m) != "[rt_a=paused]" {
			t.Fatalf("setup: the fresh Routines list shows %s", s.shown(d.m))
		}
	}
	// 5. Deliver the old answer, then release the list and complete every
	// snapshot against the new store.
	d.deliver(old)
	waited := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
	answer := h.answer(waited, "")
	want, snapshots, cursor := s.shown(shownBy(h.snapshot())), 0, answer.value.Snapshot.Sequence
	if s.fresh {
		// The host read the snapshot; the store changes, and the surface
		// read from it now shows the change too. It is answered while the
		// snapshot is in flight, knowing only the snapshot's sequence, so
		// the host may have read either first: the snapshot leaves the
		// surface's list and owes a confirmation, which the next poll
		// takes.
		h.sequence++
		h.next = h.sequence
		h.results = append([]store.Result{{ID: h.sequence, Kind: "note", Content: fmt.Sprint("result ", h.sequence)}}, h.results...)
		h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: h.sequence, Title: fmt.Sprint("task ", h.sequence), Lifecycle: "open", Group: store.GroupWaiting})
		d.answerAll(d.run(d.m.gotoSurface(s.kind)))
		want, snapshots = s.shown(d.m), 1
	}
	d.answerAll(d.deliver(answer))
	if d.m.sequence != cursor || s.shown(d.m) != want {
		t.Fatalf("after the snapshot that waited: sequence %d showing %s; want %s at %d", d.m.sequence, s.shown(d.m), want, cursor)
	}
	// 6. Four polls from the client's own cursor end where main ends.
	if got := d.cursorPolls(4); d.m.sequence != h.sequence || s.shown(d.m) != s.shown(shownBy(h.snapshot())) || got != snapshots {
		t.Fatalf("after the polls: sequence %d showing %s, %d snapshots; want %s at %d, %d snapshots", d.m.sequence, s.shown(d.m), got, s.shown(shownBy(h.snapshot())), h.sequence, snapshots)
	}
}

// Review 15 finding P2 1, the reviewer's six steps and neighbors, as on
// main: an answer read from a store the host has since replaced numbers its
// sequence in that store, so a snapshot of the new store that waited
// behind it replaces what it wrote, whatever the two sequences say: at a
// new store at 2 or 1 after a poll rebuilt the client's sequence, at a new
// empty store at 0 with no poll, after two replacements in a row, for a
// board, and for a routine inspected in the old store over a Routines list
// read from the new one. Each ends where main ends after four polls, with
// no extra snapshot. A surface read from the new store after the old answer,
// while the snapshot is in flight, stays, since the host may have read it
// after the snapshot, and the snapshot owes a confirmation, which shows the
// surface's change.
func TestAnAnswerFromAReplacedStoreIsNeverKeptOverASnapshot(t *testing.T) {
	for _, s := range []historySchedule{
		{name: "Results/At2/Rebuilt", kind: "Results", replacement: 2, rebuild: true},
		{name: "Results/At1/Rebuilt", kind: "Results", replacement: 1, rebuild: true},
		{name: "Results/At0/Empty", kind: "Results", replacement: 0},
		{name: "Results/At2/Twice", kind: "Results", replacement: 2, twice: true},
		{name: "Tasks/At2/Rebuilt", kind: "Tasks", replacement: 2, rebuild: true},
		{name: "Tasks/At0/Empty", kind: "Tasks", replacement: 0},
		{name: "Routines/At2/Rebuilt", kind: "Routines", replacement: 2, rebuild: true},
		{name: "Routines/At0", kind: "Routines", replacement: 0},
		{name: "Results/At2/Fresh", kind: "Results", replacement: 2, rebuild: true, fresh: true},
		{name: "Tasks/At2/Fresh", kind: "Tasks", replacement: 2, rebuild: true, fresh: true},
	} {
		t.Run(s.name, s.run)
	}
}

// Seed 2996 of the settle test with store replacements, reduced: a snapshot
// in flight when the host tells the client to resynchronize was read from
// the replaced store, at a sequence the new store reaches only later. Its
// projection applies, as main applies it, but it leaves the update position
// and what the client knows of the new store where the resynchronization
// put them, so the new store's snapshot at a lower sequence still applies,
// a Results list read from the new store while that snapshot waits is
// replaced by it, and
// the polls follow the new store. Main moves its cursor to the old store's
// sequence, ignores the new store's snapshot as older, and once the new
// store reaches that sequence its polls report nothing, so it keeps the
// replaced store's results.
func TestASnapshotFromTheReplacedStoreLeavesTheUpdatePosition(t *testing.T) {
	h := viewHost(6)
	d := drivenClient(t, h)
	refresh := sentRequest(t, d.deliver(ctrlKey('r')), "snapshot")
	old := h.answer(refresh, "")
	h.replace(2, false)
	h.results = []store.Result{{ID: 7, Kind: "note", Content: "result 7"}}
	h.next = 7
	if sent := d.deliver(h.poll(d.m)); len(sent) != 0 || !d.m.reads.discard || d.m.sequence != 0 {
		t.Fatalf("setup: the resynchronization: sent %d, sequence %d (reads %+v)", len(sent), d.m.sequence, d.m.reads)
	}
	// The refresh's list goes first; the new store's snapshot waits.
	sent := d.deliver(old)
	if d.m.sequence != 0 || d.m.known != 0 || ids(d.m.results) != ids(old.value.Snapshot.Results) || !d.m.reads.wanted[readSnapshot] {
		t.Fatalf("the snapshot from the replaced store: sequence %d known %d results %s (reads %+v)", d.m.sequence, d.m.known, ids(d.m.results), d.m.reads)
	}
	d.answerAll(d.run(d.m.gotoSurface("Results")))
	add(h, "note")
	if snapshots := d.answerAll(sent); snapshots != 1 || d.m.sequence != 3 || ids(d.m.results) != "[3 7]" {
		t.Fatalf("the new store's snapshot: %d snapshots, sequence %d results %s", snapshots, d.m.sequence, ids(d.m.results))
	}
	for range 3 {
		add(h, "note")
	}
	if d.cursorPolls(4); d.m.sequence != 6 || ids(d.m.results) != ids(h.snapshot().Results) {
		t.Fatalf("after the polls: sequence %d results %s, host %s", d.m.sequence, ids(d.m.results), ids(h.snapshot().Results))
	}
}

// A snapshot that waited and was sent before a resynchronization may have
// been read from either store: it applies, but it leaves a Results list
// read from the new store after it was sent, which the host may have read
// after it, and owes a confirmation. The new store's snapshot that follows,
// sent after that list, shows the new store and confirms it. Main applies
// the older snapshot over the list until that snapshot.
func TestASnapshotSentBeforeAResynchronizationLeavesANewerList(t *testing.T) {
	h := viewHost(3)
	d := drivenClient(t, h)
	sent := d.run(d.m.gotoSurface("Connections"))
	d.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
	list := sentRequest(t, sent, "list-connections")
	if sent := d.run(d.m.gotoSurface("Thread")); len(sent) != 0 || !d.m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the snapshot did not wait (sent %d)", len(sent))
	}
	// Results is read while the snapshot waits, then the snapshot is sent
	// and read from the old store.
	d.answerAll(d.run(d.m.gotoSurface("Results")))
	waited := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
	old := h.answer(waited, "")
	// The store is replaced at 2, below the client's cursor, so the poll is
	// told to resynchronize; the new store then reaches 10, and the poll
	// from its start reports every update.
	h.replace(2, false)
	d.deliver(h.poll(d.m))
	h.sequence, h.results, h.next = 10, []store.Result{{ID: 11, Kind: "note", Content: "result 11"}}, 11
	if d.deliver(h.poll(d.m)); d.m.known != 10 || d.m.history != 1 {
		t.Fatalf("setup: the polls: known %d history %d", d.m.known, d.m.history)
	}
	if d.answerAll(d.run(d.m.gotoSurface("Results"))); ids(d.m.results) != "[11]" {
		t.Fatalf("setup: Results from the new store: %s", ids(d.m.results))
	}
	sent = d.deliver(old)
	if ids(d.m.results) != "[11]" || d.m.sequence != 0 || !d.m.reads.confirm {
		t.Fatalf("the snapshot sent before the resynchronization: sequence %d results %s confirming %t, want [11] at 0, confirming", d.m.sequence, ids(d.m.results), d.m.reads.confirm)
	}
	if d.answerAll(sent); d.m.sequence != 10 || ids(d.m.results) != "[11]" || d.m.reads.confirm || d.cursorPolls(4) != 0 {
		t.Fatalf("the new store's snapshot: sequence %d results %s confirming %t", d.m.sequence, ids(d.m.results), d.m.reads.confirm)
	}
}

// Review 16 finding P2 1, the reviewer's five steps and neighbors: a store
// replaced with no poll saying so. The client knows sequence 10 from a poll
// whose snapshot waits behind the list opening Connections, and reads the
// surface, or inspects routine rt_a, from the store at 10. The store is then
// replaced at 2, with every update up to 2, so a poll from the client's
// cursor at 1 would report an update, not a resynchronization. The waited
// snapshot, sent knowing 10, answers 2: a store's sequence never goes back,
// so the client starts a new store history, as if a poll had said so,
// keeps nothing read before, replays no inspection, and takes the
// snapshot's position. It ends on the new store's list where main, whose
// next poll from 10 is told to resynchronize, ends too, with no extra
// snapshot. A snapshot at the sequence the client knew, here a store
// replaced at 10 itself, contradicts nothing, but the host read it after
// the list the client read at 10, so the snapshot's list shows at once, with no extra snapshot,
// where main keeps the replaced store's list until the store changes
// (review 19 finding P2 1). One above it is an ordinary snapshot.
func TestASnapshotBelowWhatTheClientKnewStartsANewHistory(t *testing.T) {
	for _, c := range []struct {
		name, kind  string
		replacement int64
	}{
		{"Results", "Results", 2},
		{"Routines", "Routines", 2},
		{"Tasks", "Tasks", 2},
		{"Results/AtTheKnownSequence", "Results", 10},
		{"Results/AboveTheKnownSequence", "Results", 12},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			s := historySchedule{kind: c.kind}
			s.store(h, 1, "active")
			d := drivenClient(t, h)
			// 1. Open Connections, answer everything but the list.
			sent := d.run(d.m.gotoSurface("Connections"))
			d.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
			list := sentRequest(t, sent, "list-connections")
			// 2. The store reaches 10; the poll reports 2 to 10, and its
			// snapshot waits.
			h.sequence, h.next = 10, 10
			s.store(h, 10, "active")
			if sent := d.deliver(h.poll(d.m)); len(sent) != 0 || d.m.sequence != 1 || d.m.known != 10 || !d.m.reads.wanted[readSnapshot] {
				t.Fatalf("setup: the poll: sent %d, sequence %d known %d", len(sent), d.m.sequence, d.m.known)
			}
			// 3. Read the surface, or inspect rt_a, from the store at 10.
			if c.kind == "Routines" {
				typed, cmd := typeCommand(t, d.m, "/routine-inspect rt_a")
				d.answerAll(d.run(typed, cmd))
			} else {
				d.answerAll(d.run(d.m.gotoSurface(c.kind)))
			}
			if s.shown(d.m) != s.shown(shownBy(h.snapshot())) {
				t.Fatalf("setup: the surface shows %s", s.shown(d.m))
			}
			// 4. Replace the store, or let it reach 12, then release the
			// list and answer everything against the new store.
			switch {
			case c.replacement > 10:
				h.sequence, h.next = c.replacement, c.replacement
				s.store(h, c.replacement, "active")
			default:
				h.replace(c.replacement, false)
				s.store(h, 20, "paused")
				h.routines = []store.RoutineView{}
			}
			if poll := h.poll(d.m); poll.updates.Resnapshot {
				t.Fatal("setup: a poll would have told the client to resynchronize")
			}
			snapshots := d.answerAll(d.deliver(h.answer(list, "")))
			want, history := s.shown(shownBy(h.snapshot())), uint64(0)
			if c.replacement < 10 {
				history = 1
			}
			if snapshots != 1 || d.m.sequence != c.replacement || d.m.known != c.replacement || d.m.history != history || s.shown(d.m) != want {
				t.Fatalf("after the snapshot: %d snapshots, sequence %d known %d history %d showing %s; want %s at %d, history %d", snapshots, d.m.sequence, d.m.known, d.m.history, s.shown(d.m), want, c.replacement, history)
			}
			// 5. Four polls from the client's own cursor take no snapshot.
			if got := d.cursorPolls(4); got != 0 || d.m.sequence != c.replacement || s.shown(d.m) != want {
				t.Fatalf("after the polls: %d snapshots, sequence %d showing %s; want %s", got, d.m.sequence, s.shown(d.m), want)
			}
		})
	}
}
