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
// store is never known to be as new as a snapshot of the new one.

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
	// twice replaces the store a second time before the client polls from
	// the new start.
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
	// 3. Replace the store; the poll from 10 is told to resynchronize, and
	// its snapshot waits behind the list.
	resynchronize := func(sequence int64) {
		t.Helper()
		h.replace(sequence)
		s.store(h, sequence, "paused")
		if sent := d.deliver(h.poll(d.m)); len(sent) != 0 || !d.m.reads.wanted[readSnapshot] || d.m.sequence != 0 || d.m.known != 0 {
			t.Fatalf("setup: the resynchronization: sent %d, sequence %d known %d (reads %+v)", len(sent), d.m.sequence, d.m.known, d.m.reads)
		}
	}
	if s.twice {
		resynchronize(5)
	}
	resynchronize(s.replacement)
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
	want, snapshots := s.shown(shownBy(h.snapshot())), 0
	if s.fresh {
		// The host read the snapshot; the store changes, and the surface
		// read from it now shows the change too.
		h.sequence++
		h.next = h.sequence
		h.results = append([]store.Result{{ID: h.sequence, Kind: "note", Content: fmt.Sprint("result ", h.sequence)}}, h.results...)
		h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: h.sequence, Title: fmt.Sprint("task ", h.sequence), Lifecycle: "open", Group: store.GroupWaiting})
		d.answerAll(d.run(d.m.gotoSurface(s.kind)))
		want, snapshots = s.shown(shownBy(h.snapshot())), 1
	}
	d.answerAll(d.deliver(answer))
	if d.m.sequence != answer.value.Snapshot.Sequence || s.shown(d.m) != want {
		t.Fatalf("after the snapshot that waited: sequence %d showing %s; want %s at %d", d.m.sequence, s.shown(d.m), want, answer.value.Snapshot.Sequence)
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
// no extra snapshot. A surface read from the new store after the old answer
// is as new as the snapshot and stays, at no cost.
func TestAnAnswerFromAReplacedStoreIsNeverKeptOverASnapshot(t *testing.T) {
	for _, s := range []historySchedule{
		{name: "Results/At2/Rebuilt", kind: "Results", replacement: 2, rebuild: true},
		{name: "Results/At1/Rebuilt", kind: "Results", replacement: 1, rebuild: true},
		{name: "Results/At0/Empty", kind: "Results", replacement: 0},
		{name: "Results/At2/Twice", kind: "Results", replacement: 2, rebuild: true, twice: true},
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
// known to include nothing the snapshot shows and is replaced by it, and
// the polls follow the new store. Main moves its cursor to the old store's
// sequence, ignores the new store's snapshot as older, and once the new
// store reaches that sequence its polls report nothing, so it keeps the
// replaced store's results.
func TestASnapshotFromTheReplacedStoreLeavesTheUpdatePosition(t *testing.T) {
	h := viewHost(6)
	d := drivenClient(t, h)
	refresh := sentRequest(t, d.deliver(ctrlKey('r')), "snapshot")
	old := h.answer(refresh, "")
	h.replace(2)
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
// been read from either store, so nothing is known to be as new as it: like
// main's, it applies in full, even over a Results list read from the new
// store at a sequence its own does not reach, and the new store's snapshot
// that follows shows the new store.
func TestASnapshotSentBeforeAResynchronizationKeepsNothing(t *testing.T) {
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
	h.replace(10)
	h.results = []store.Result{{ID: 11, Kind: "note", Content: "result 11"}}
	h.next = 11
	d.deliver(h.poll(d.m))
	if d.deliver(h.poll(d.m)); d.m.known != 10 || d.m.history != 1 {
		t.Fatalf("setup: the polls: known %d history %d", d.m.known, d.m.history)
	}
	if d.answerAll(d.run(d.m.gotoSurface("Results"))); ids(d.m.results) != "[11]" {
		t.Fatalf("setup: Results from the new store: %s", ids(d.m.results))
	}
	sent = d.deliver(old)
	if ids(d.m.results) != ids(old.value.Snapshot.Results) || d.m.sequence != 0 {
		t.Fatalf("the snapshot sent before the resynchronization: sequence %d results %s, want %s", d.m.sequence, ids(d.m.results), ids(old.value.Snapshot.Results))
	}
	if d.answerAll(sent); d.m.sequence != 10 || ids(d.m.results) != "[11]" || d.cursorPolls(4) != 0 {
		t.Fatalf("the new store's snapshot: sequence %d results %s", d.m.sequence, ids(d.m.results))
	}
}
