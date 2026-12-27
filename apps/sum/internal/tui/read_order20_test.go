package tui

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 20's findings: a snapshot in flight while a
// list or board is answered, which the host may have read in either order,
// from the store the snapshot read or one that replaced it; the snapshot
// that confirms it, at sequence zero too, sent once and not again when
// rejected; a poll in flight across a snapshot's delivery; and an older
// snapshot that lacks a view the operator opened since.

// inFlight is one schedule of review 20 finding P2 1 and its neighbors.
// The Connections list is held and Thread opened, so its snapshot waits;
// with first, the surface is read at 1 meanwhile. The list is released, so
// the snapshot is sent, and the surface is read again while it is in
// flight. The store reaches 10 with item 10 and is replaced by a
// contiguous one at replacement with item 23. The host reads the snapshot
// before the replacement and the surface after it (SnapshotReadFirst, the
// reviewer's order), or the surface before and the snapshot after
// (SurfaceReadFirst); the surface's answer is delivered first. The snapshot
// moves to its own sequence, leaves the surface's list and owes a
// confirmation. Five cursor polls end where the host is, taking one
// snapshot.
type inFlight struct {
	kind          string
	first         bool
	replacement   int64
	snapshotFirst bool
}

func (s inFlight) name() string {
	order := map[bool]string{true: "SnapshotReadFirst", false: "SurfaceReadFirst"}[s.snapshotFirst]
	read := map[bool]string{true: "FirstRead", false: "NoFirstRead"}[s.first]
	return fmt.Sprintf("%s/%s/At%d/%s", s.kind, read, s.replacement, order)
}

func (s inFlight) run(t *testing.T) {
	same := sameSequence{kind: s.kind}
	shown := keptSchedule{kind: s.kind}.shown
	h := &storeHost{rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	same.store(h, 1, 1)
	surface := func(d *driven) response {
		return sentRequest(t, d.run(d.m.gotoSurface(s.kind)), map[string]string{"Results": "list-results", "Tasks": "board"}[s.kind])
	}
	d := drivenClient(t, h)
	sent := d.run(d.m.gotoSurface("Connections"))
	d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
	list := sentRequest(t, sent, "list-connections")
	if sent := d.run(d.m.gotoSurface("Thread")); len(sent) != 0 {
		t.Fatalf("setup: Thread's snapshot was sent at once (%d)", len(sent))
	}
	if s.first {
		d.answerAll([]response{surface(d)})
	}
	held := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
	again := surface(d)
	same.store(h, 10, 10)
	var snapshot, answer response
	if s.snapshotFirst {
		snapshot = h.answer(held, "")
	} else {
		answer = h.answer(again, "")
	}
	h.replace(s.replacement, false)
	same.store(h, s.replacement, 23)
	if s.snapshotFirst {
		answer = h.answer(again, "")
	} else {
		snapshot = h.answer(held, "")
	}
	if sent := d.deliver(answer); len(sent) != 0 {
		t.Fatalf("setup: the surface's answer sent %d requests", len(sent))
	}
	listed := shown(d.m)
	if sent := d.deliver(snapshot); len(sent) != 0 {
		t.Fatalf("the snapshot sent %d requests at once", len(sent))
	}
	// A snapshot below the 1 the client knew when it sent it starts a new
	// history, and still leaves the list: the host may have read that list
	// from the new store too.
	if own := snapshot.value.Snapshot; !d.m.reads.confirm || d.m.sequence != own.Sequence || shown(d.m) != listed {
		t.Errorf("the snapshot at %d: confirming %t, sequence %d, showing %s; want the list answered meanwhile, %s, at its sequence, confirming", own.Sequence, d.m.reads.confirm, d.m.sequence, shown(d.m), listed)
	}
	if snapshots := d.cursorPolls(5); snapshots != 1 {
		t.Errorf("five polls took %d snapshots, want 1", snapshots)
	}
	if want := (keptSchedule{kind: s.kind}).hosted(h, false); d.m.sequence != h.sequence || shown(d.m) != want {
		t.Fatalf("after five polls: sequence %d showing %s; want %s at %d", d.m.sequence, shown(d.m), want, h.sequence)
	}
}

// Review 20 finding P2 1, both of its reviewer's schedules (Results, with
// and without the first read, replaced at 10, the snapshot read first) and
// neighbors: for Results and Tasks, a store replaced at the snapshot's
// sequence, below it, or at zero, the host reading the snapshot and the
// surface in either order. The snapshot moves to its own sequence, leaves
// the list answered while it was in flight and owes a confirmation, which
// the next poll takes and which shows the host's store.
func TestAListAnsweredWhileASnapshotIsInFlightEndsOnTheHostsStore(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"Results", "Tasks"} {
		for _, first := range []bool{true, false} {
			for _, replacement := range []int64{10, 3, 0} {
				for _, snapshotFirst := range []bool{true, false} {
					s := inFlight{kind: kind, first: first, replacement: replacement, snapshotFirst: snapshotFirst}
					t.Run(s.name(), s.run)
				}
			}
		}
	}
}

// heldThread holds the Connections list, opens Thread, so its snapshot
// waits, reads the surface meanwhile with first, releases the list, and
// returns the snapshot sent.
func heldThread(t *testing.T, d *driven, first string) response {
	t.Helper()
	sent := d.run(d.m.gotoSurface("Connections"))
	d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
	list := sentRequest(t, sent, "list-connections")
	if sent := d.run(d.m.gotoSurface("Thread")); len(sent) != 0 {
		t.Fatalf("setup: Thread's snapshot was sent at once (%d)", len(sent))
	}
	if first != "" {
		d.answerAll(d.run(d.m.gotoSurface(first)))
	}
	return sentRequest(t, d.deliver(d.h.answer(list, "")), "snapshot")
}

// Review 20 finding P2 2's reduced schedule: an empty store at zero; Thread's
// snapshot waits behind the Connections list while an empty Results list
// is read; the snapshot is sent; the store reaches 1 with result 17 and
// Results is read again; the store is replaced by an empty one at zero,
// from which the host reads the snapshot. The snapshot owes one more even
// at zero, and the next poll takes it: the client ends at zero with no
// results.
func TestAListAnsweredWhileASnapshotIsInFlightAtZeroEndsOnTheHostsStore(t *testing.T) {
	h := &storeHost{rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, results: []store.Result{}}
	d := drivenClient(t, h)
	held := heldThread(t, d, "Results")
	h.sequence, h.next, h.results = 1, 17, []store.Result{{ID: 17, Kind: "note", Content: "result 17"}}
	d.answerAll(d.run(d.m.gotoSurface("Results")))
	h.replace(0, false)
	h.results = []store.Result{}
	d.answerAll(d.deliver(h.answer(held, "")))
	if snapshots := d.cursorPolls(5); snapshots != 1 {
		t.Fatalf("five polls took %d snapshots, want 1", snapshots)
	}
	if d.m.sequence != 0 || len(d.m.results) != 0 {
		t.Fatalf("after five polls: sequence %d results %v; want no results at 0", d.m.sequence, sortedResults(d.m.results))
	}
}

// Review 20 finding P2 2's seed and the seeds earlier sweeps failed, each
// with its stream and length, through the settle test's harness. Repair
// 21's sweep found the last four: in 117881 a snapshot sent once a poll
// told the client of a replaced store fails with no confirmation owed, so
// nothing asks again and settling ends with the operator's refresh, which
// is then compared with the host; in the other three a snapshot read from
// the replaced store applies at or above what the poll told, which hides
// the telling from the client, as from main. Repair 23's sweep found
// 407043, where the operator-open check compared a view's rows with a
// store nothing told the client of. Repair 24's trial sweep found the
// last three, where the harness took a held connection read for the one
// in flight after a later one abandoned it.
func TestSeededSchedulesSweepsFoundSettle(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		seed, stream      uint64
		events            int
		refreshed, hidden bool
	}{
		{25297, 17, 95, false, true}, {25203, 18, 115, false, false}, {15890, 17, 95, false, false}, {21120, 18, 115, false, false},
		{117881, 17, 95, true, false}, {111871, 18, 115, false, true}, {121277, 18, 115, false, true}, {105805, 18, 115, false, true},
		// The operator's successful open, in a store replaced at the
		// client's own sequence that nothing told it of: the view stays
		// chosen, and its rows are not compared with the host's.
		{407043, 17, 95, false, false},
		// A connection read sent while another is held abandons it, so
		// only the latest one sent answers (repair 24): Connections
		// opened, a refresh, and an answered poll's snapshot.
		{500149, 17, 95, false, false}, {500156, 17, 95, false, false}, {500221, 17, 95, false, false},
	} {
		t.Run(fmt.Sprintf("PCG(%d,%d)x%d", c.seed, c.stream, c.events), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(c.seed, c.stream))
			r := newSeededRun(t, c.seed, rng)
			for range c.events {
				r.event(rng)
			}
			r.settle(rng.IntN)
			if diff := r.differences(); diff != "" {
				t.Fatalf("after settling:\n%s\nschedule:\n%s", diff, strings.Join(r.log, "\n"))
			}
			if (r.refreshed > 0) != c.refreshed || (r.hidden > 0) != c.hidden {
				t.Fatalf("refreshed %d times, %d tellings hidden; want refreshed %t, hidden %t\nschedule:\n%s", r.refreshed, r.hidden, c.refreshed, c.hidden, strings.Join(r.log, "\n"))
			}
		})
	}
}

// pollAcross is one poll held across a snapshot's delivery in one
// store at 1 (review 20 finding P2 3 and its neighbors). The connection is
// inspected, so its custody shows. Thread's snapshot waits behind the
// Connections list while Results is read, and is sent; the poll is asked
// from the cursor at 1 and its answer held; Results is read again with
// again; the snapshot is delivered, the inspection it asks for answered,
// and the held poll delivered.
type pollAcross struct {
	name  string
	again bool
	// change moves the store to 2 before the host reads the poll, so it
	// reports an update, and raise before it reads the snapshot, so the
	// snapshot raises the cursor past the poll's.
	change, raise bool
}

// The poll held across a snapshot's delivery, answered with no update or
// with one, and the snapshot raising the cursor or leaving it, with a list
// answered while the snapshot was in flight or not: no poll answer is taken
// for a replacement of an unchanged store, so the store history, the reads
// in flight and the custody shown stay, and the client ends at the host's
// sequence showing its results, having taken the snapshots the answers
// call for.
func TestAPollHeldAcrossASnapshotsDeliveryTakesNoReplacement(t *testing.T) {
	for _, c := range []pollAcross{
		{name: "Empty/ListInFlight", again: true},
		{name: "Empty/NoListInFlight"},
		{name: "Empty/SnapshotRaisesTheCursor", again: true, raise: true},
		{name: "Update/ListInFlight", again: true, change: true},
		{name: "Update/SnapshotRaisesTheCursor", again: true, change: true, raise: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &storeHost{rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			sameSequence{kind: "Results"}.store(h, 1, 1)
			d := drivenClient(t, h)
			d.answerAll(d.run(d.m.gotoSurface("Connections")))
			d.answerAll(d.run(d.m.inspectSelectedConnection()))
			if d.m.credentialStates["cn_a"] != "ready" {
				t.Fatalf("setup: custody %v", d.m.credentialStates)
			}
			held := heldThread(t, d, "Results")
			change := func() { sameSequence{kind: "Results"}.store(h, 2, 2) }
			var snapshot response
			var polled pollResponse
			switch {
			case c.raise && !c.change:
				polled = h.poll(d.m)
				change()
				snapshot = h.answer(held, "")
			case c.raise:
				change()
				snapshot = h.answer(held, "")
				polled = h.poll(d.m)
			case c.change:
				snapshot = h.answer(held, "")
				change()
				polled = h.poll(d.m)
			default:
				snapshot = h.answer(held, "")
				polled = h.poll(d.m)
			}
			if c.again {
				d.answerAll(d.run(d.m.gotoSurface("Results")))
			}
			d.answerAll(d.deliver(snapshot))
			history, owed := d.m.history, d.m.reads.confirm
			if d.m.credentialStates["cn_a"] != "ready" {
				t.Fatalf("setup: custody after the snapshot %v", d.m.credentialStates)
			}
			sent := d.deliver(polled)
			if d.m.history != history || d.m.credentialStates["cn_a"] != "ready" || d.m.reads.discard {
				t.Fatalf("the held poll: history %d (was %d), custody %v, discard %t", d.m.history, history, d.m.credentialStates, d.m.reads.discard)
			}
			snapshots := d.answerAll(sent) + d.cursorPolls(4)
			want := map[bool]int{true: 1}[owed || len(polled.updates.Items) > 0]
			if snapshots != want || d.m.history != history || d.m.sequence != h.sequence || ids(d.m.results) != ids(h.results) {
				t.Fatalf("after the poll and four more: %d snapshots (want %d), history %d (was %d), sequence %d results %s; want %d %s", snapshots, want, d.m.history, history, d.m.sequence, ids(d.m.results), h.sequence, ids(h.results))
			}
		})
	}
}

// Review 20 finding P2 4, under review 21's guarantee: in one unchanged
// store at 1, Results is read while Thread's snapshot waits and again while
// it is in flight, and each snapshot the client sends after it is rejected.
// The confirmation is owed until one applies: each of five answered polls
// asks for it once, never while one is in flight, the notice shows the
// rejection and the cursor stays at 1. The next accepted one ends it, and
// further polls take none.
func TestARejectedConfirmationIsAskedForOncePerAnsweredPoll(t *testing.T) {
	h := &storeHost{rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	sameSequence{kind: "Results"}.store(h, 1, 1)
	d := drivenClient(t, h)
	held := heldThread(t, d, "Results")
	d.answerAll(d.run(d.m.gotoSurface("Results")))
	d.answerAll(d.deliver(h.answer(held, "")))
	for poll := range 5 {
		sent := d.deliver(h.poll(d.m))
		if len(sent) != 1 || sent[0].command != "snapshot" {
			t.Fatalf("poll %d sent %d requests, want the one snapshot owed", poll, len(sent))
		}
		if again := d.deliver(h.poll(d.m)); len(again) != 0 {
			t.Fatalf("a poll while the confirmation was in flight sent %d requests", len(again))
		}
		if more := d.deliver(failedList(h.answer(sent[0], ""), locked)); len(more) != 0 {
			t.Fatalf("the rejection sent %d requests", len(more))
		}
	}
	if !d.m.reads.confirm || d.m.sequence != 1 || !strings.Contains(d.m.notice, "database is locked") {
		t.Fatalf("after five rejections: confirming %t, cursor %d, notice %q", d.m.reads.confirm, d.m.sequence, d.m.notice)
	}
	if snapshots := d.cursorPolls(1) + d.cursorPolls(4); snapshots != 1 || d.m.reads.confirm || d.m.notice != "" {
		t.Fatalf("after the host accepts: %d snapshots, confirming %t, notice %q; want 1", snapshots, d.m.reads.confirm, d.m.notice)
	}
}

// Review 20 P3 1: with three results and only the notes view saved,
// Thread's snapshot waits behind the Connections list, is sent and read at
// 3; the summaries view is saved at 4 and opened, showing [1]; then the
// older snapshot, which lists only the notes view, is delivered. It was
// sent before the read that showed the view, so it is no proof the view was
// removed: the view stays chosen with its rows and no notice, and after five
// polls it still shows the host's evaluation of it.
func TestAnOlderSnapshotLackingAViewOpenedSinceKeepsIt(t *testing.T) {
	h := viewHost(3)
	h.views = slices.DeleteFunc(openable(), func(view store.View) bool { return view.Name == "summaries" })
	d := drivenClient(t, h)
	held := heldThread(t, d, "")
	snapshot := h.answer(held, "")
	h.sequence, h.next = 4, 4
	h.views = openable()
	r := &viewRun{driven: d}
	r.open("summaries")
	d.answerAll(d.deliver(snapshot))
	if d.m.choice.name != "summaries" || ids(d.m.results) != "[1]" || strings.Contains(d.m.notice, "no longer saved") {
		t.Fatalf("the older snapshot: chosen %q results %s notice %q; want summaries [1] and no notice", d.m.choice.name, ids(d.m.results), d.m.notice)
	}
	d.cursorPolls(5)
	if d.m.choice.name != "summaries" || ids(d.m.results) != ids(h.summaries()) || r.marked() {
		t.Fatalf("after five polls: chosen %q results %s marked %t; want summaries %s", d.m.choice.name, ids(d.m.results), r.marked(), ids(h.summaries()))
	}
}
