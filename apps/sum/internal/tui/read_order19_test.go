package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 19's findings: a waited snapshot and a list
// or board written meanwhile at the snapshot's own sequence; the snapshot
// a failed Results list owes while another is only wanted; and the answer
// order of the reads of a view across choices.

// sameSequence is one schedule of review 19 finding P2 1 and its
// neighbors. The Connections list is held and Thread opened, so its
// snapshot waits; the surface is read at 1 (written while the snapshot
// waits); the list is released and the snapshot sent. The store reaches
// 10, a poll reports it, and its snapshot is queued behind the one sent;
// the surface is read again, knowing 10, while that snapshot is in
// flight. The store is replaced by a contiguous one at replacement with
// item 23. The second surface read and the snapshot sent are read by the
// host in order: the surface first, from the old store, or the snapshot
// first, from the old store, the surface then from the new one. The queued
// snapshot, sent after the first one applied, is the confirmation that
// snapshot owes for the surface answered while it was in flight, and is
// rejected; the confirmation stays owed until one applies, so five cursor
// polls end where the host is, even where the host read the snapshot first
// from the store replaced at its own sequence, which no poll reports.
type sameSequence struct {
	kind          string
	replacement   int64
	snapshotFirst bool
}

func (s sameSequence) name() string {
	order := map[bool]string{true: "SnapshotReadFirst", false: "SurfaceReadFirst"}[s.snapshotFirst]
	return fmt.Sprintf("%s/At%d/%s", s.kind, s.replacement, order)
}

// store sets h to sequence with item id of the schedule's kind.
func (s sameSequence) store(h *storeHost, sequence, id int64) {
	h.sequence, h.next = sequence, sequence
	h.results = []store.Result{{ID: id, Kind: "note", Content: fmt.Sprint("result ", id)}}
	h.tasks = []store.WorkTask{{ID: id, Title: fmt.Sprint("task ", id), Lifecycle: "open", Group: store.GroupWaiting}}
}

func (s sameSequence) run(t *testing.T) {
	h := &storeHost{rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	s.store(h, 1, 1)
	shown := keptSchedule{kind: s.kind}.shown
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
	d.answerAll([]response{surface(d)})
	held := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
	s.store(h, 10, 10)
	if sent := d.deliver(h.poll(d.m)); len(sent) != 0 || d.m.known != 10 {
		t.Fatalf("setup: the poll's snapshot did not wait (sent %d, known %d)", len(sent), d.m.known)
	}
	again := surface(d)
	var snapshot response
	if s.snapshotFirst {
		snapshot = h.answer(held, "")
	} else {
		d.answerAll([]response{again})
	}
	h.replace(s.replacement, false)
	s.store(h, s.replacement, 23)
	if s.snapshotFirst {
		d.answerAll([]response{again})
	} else {
		snapshot = h.answer(held, "")
	}
	queued := sentRequest(t, d.deliver(snapshot), "snapshot")
	d.answerAll(d.deliver(failedList(h.answer(queued, ""), locked)))
	d.cursorPolls(5)
	want := (keptSchedule{kind: s.kind}).hosted(h, false)
	if d.m.sequence != h.sequence || shown(d.m) != want {
		t.Fatalf("after five polls: sequence %d showing %s; want %s at %d", d.m.sequence, shown(d.m), want, h.sequence)
	}
}

// Review 19 finding P2 1, its reviewer's schedule (Results, replaced at
// 10, the surface read first) and neighbors: for Results and Tasks, a
// store replaced at the snapshot's own sequence, 10, or below it, at 3,
// with the second surface read and the snapshot read by the host in
// either order, and the first confirmation rejected. After five polls the
// client ends on the host's store at its sequence, also for the replacement
// at 10 with the snapshot read first, where main keeps the replaced store's
// item.
func TestASnapshotAndAListAtItsSequenceEndOnTheHostsStore(t *testing.T) {
	for _, kind := range []string{"Results", "Tasks"} {
		for _, replacement := range []int64{10, 3} {
			for _, snapshotFirst := range []bool{false, true} {
				s := sameSequence{kind: kind, replacement: replacement, snapshotFirst: snapshotFirst}
				t.Run(s.name(), s.run)
			}
		}
	}
}

// The schedule with no second surface read: the surface is read at 10,
// knowing 10, while the poll's snapshot waits behind the held Connections
// list; the store is replaced by a contiguous one at 10 with item 30
// before the list is released and the snapshot sent and read. The host
// read the surface before the snapshot, so the snapshot's store shows at
// once and stays through four polls, with no further snapshot. Main
// answered its snapshot first, from the old store, and keeps the old
// store's item (repair 18's probe R16History/At10).
func TestASnapshotReadAfterAListAtItsSequenceShowsAtOnce(t *testing.T) {
	for _, kind := range []string{"Results", "Tasks"} {
		t.Run(kind, func(t *testing.T) {
			s := sameSequence{kind: kind}
			shown := keptSchedule{kind: kind}.shown
			h := &storeHost{rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			s.store(h, 1, 1)
			d := drivenClient(t, h)
			sent := d.run(d.m.gotoSurface("Connections"))
			d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
			list := sentRequest(t, sent, "list-connections")
			s.store(h, 10, 10)
			if sent := d.deliver(h.poll(d.m)); len(sent) != 0 {
				t.Fatalf("setup: the poll's snapshot was sent at once (%d)", len(sent))
			}
			d.answerAll(d.run(d.m.gotoSurface(kind)))
			h.replace(10, false)
			s.store(h, 10, 30)
			waited := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
			d.answerAll(d.deliver(h.answer(waited, "")))
			want := keptSchedule{kind: kind}.hosted(h, false)
			if d.m.sequence != 10 || shown(d.m) != want {
				t.Fatalf("after the snapshot: sequence %d showing %s; want %s at 10", d.m.sequence, shown(d.m), want)
			}
			if snapshots := d.cursorPolls(4); snapshots != 0 || shown(d.m) != want {
				t.Fatalf("after four polls: %d snapshots, showing %s; want none and %s", snapshots, shown(d.m), want)
			}
		})
	}
}

// Review 19 finding P2 2, its reviewer's schedule and neighbors: with three
// results and the summaries view open, the Connections list is held and
// Thread opened, so its snapshot is only wanted; Results opens and its list
// is rejected, which marks the view's rows and owes a snapshot. A poll
// fails, which drops the wanted snapshot unsent, and the held list is then
// answered: reaching the host, so the next poll asks for no recovery
// snapshot (the reviewer's), or unable to reach it, so it does. Either way
// the next answered poll takes exactly one snapshot, which shows the
// newest results. Neighbors: Results refused twice before the loss, the
// second finding the snapshot already owed; and the snapshot already sent
// when the list is rejected, whose answer shows the newest results and
// discharges the debt, so no poll takes another.
func TestAFailedListsSnapshotIsOwedUntilOneIsSent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		refusals int
		held     error
	}{
		{"ReachingAnswer", 1, nil},
		{"LostAnswer", 1, errors.New("connection refused")},
		{"RefusedTwice", 2, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := viewHost(3)
			r := &viewRun{driven: drivenClient(t, h)}
			r.open("summaries")
			sent := r.run(r.m.gotoSurface("Connections"))
			r.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
			list := sentRequest(t, sent, "list-connections")
			if sent := r.run(r.m.gotoSurface("Thread")); len(sent) != 0 || !r.m.reads.wanted[readSnapshot] {
				t.Fatalf("setup: Thread's snapshot did not wait (sent %d)", len(sent))
			}
			for range c.refusals {
				results := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
				r.answerAll(r.deliver(failedList(h.answer(results, ""), locked)))
			}
			if !r.marked() {
				t.Fatal("setup: the rejected list left the rows unmarked")
			}
			r.deliver(refused)
			answer := h.answer(list, "")
			if c.held != nil {
				answer = failedList(answer, c.held)
			}
			r.answerAll(r.deliver(answer))
			if r.m.connected != (c.held == nil) {
				t.Fatalf("setup: the held list left connected %t", r.m.connected)
			}
			if snapshots := r.cursorPolls(5); snapshots != 1 {
				t.Fatalf("five polls took %d snapshots, want 1", snapshots)
			}
			newestShown(t, r, "after five polls")
		})
	}
	t.Run("AlreadySent", func(t *testing.T) {
		h := viewHost(3)
		r := &viewRun{driven: drivenClient(t, h)}
		r.open("summaries")
		add(h, "note")
		snapshot := sentRequest(t, r.deliver(h.poll(r.m)), "snapshot")
		results := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
		r.answerAll(r.deliver(failedList(h.answer(results, ""), locked)))
		if !r.marked() || r.m.reads.owed {
			t.Fatalf("setup: the rejected list left marked %t owed %t", r.marked(), r.m.reads.owed)
		}
		r.answerAll(r.deliver(h.answer(snapshot, "")))
		newestShown(t, r, "after the snapshot in flight")
		if snapshots := r.cursorPolls(4); snapshots != 0 {
			t.Fatalf("four polls took %d snapshots, want none", snapshots)
		}
		newestShown(t, r, "after four polls")
	})
}

// Review 19 finding P2 3, its reviewer's schedule and neighbors: the
// answer order of the reads of a view holds across choices. With three
// results and the summaries view open, a summary is added and the read of
// the view its snapshot sends is held, read now, at 4. Summary 5 is added
// and /view-open summaries answered, showing [1 4 5]; the view is chosen
// again, the same name or after the notes view, and that read held. The
// held read at 4, sent before the newer success, then answers, read or
// rejected: it changes nothing. The read held last then answers: rejected,
// it marks the newer rows; read, it shows them.
func TestAViewReadSentBeforeANewerAnswerChangesNothingAcrossChoices(t *testing.T) {
	for _, c := range []struct {
		name   string
		via    string
		older  error
		latest error
	}{
		{"SameName/OlderSuccess/LatestRejected", "", nil, locked},
		{"SameName/OlderFailure/LatestRead", "", locked, nil},
		{"AfterNotes/OlderSuccess/LatestRejected", "notes", nil, locked},
		{"AfterNotes/OlderFailure/LatestRead", "notes", locked, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := viewHost(3)
			r := &viewRun{driven: drivenClient(t, h)}
			older := h.answer(heldOwnRead(t, r), "summaries")
			if c.older != nil {
				older = failedList(older, c.older)
			}
			add(h, "summary")
			r.open("summaries")
			if c.via != "" {
				r.open(c.via)
			}
			typed, cmd := typeCommand(t, r.m, "/view-open summaries")
			latest := sentRequest(t, r.run(typed, cmd), "open-view")
			r.answerAll(r.deliver(older))
			want := map[bool]string{true: "[2 3]", false: "[1 4 5]"}[c.via == "notes"]
			if ids(r.m.results) != want || r.marked() {
				t.Fatalf("the older read: results %s marked %t; want %s unmarked", ids(r.m.results), r.marked(), want)
			}
			answer := h.answer(latest, "summaries")
			if c.latest != nil {
				answer = failedList(answer, c.latest)
			}
			r.answerAll(r.deliver(answer))
			if c.latest == nil {
				want = "[1 4 5]"
			}
			if ids(r.m.results) != want || r.marked() != (c.latest != nil) {
				t.Fatalf("the latest read: results %s marked %t; want %s marked %t", ids(r.m.results), r.marked(), want, c.latest != nil)
			}
		})
	}
}

// Review 19 finding P2 1's schedule through the settle test's harness: the
// Results list read at 10 is delivered while the waited snapshot, read from
// the store that replaced it at 10, is in flight. The harness requires the
// snapshot to set the cursor to its own sequence, to leave the list, and,
// from its own record of that delivery, to owe a confirmation. The queued
// snapshot, sent as it applies, is rejected, so the confirmation is still
// owed; the next answered poll asks for it again, and the client ends
// showing the replacing store's result with nothing owed.
func TestTheSettleHarnessComparesAListKeptAtTheSnapshotsSequence(t *testing.T) {
	h := settleHost()
	h.next, h.results = 1, []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}
	r := newSettleRun(t, h, func(req response) bool { return req.command == "list-results" })
	r.release(r.held("snapshot", false), nil)
	r.open("Connections")
	r.release(r.held("list-provider-questions", false), nil)
	r.open("Thread")
	r.open("Results")
	r.release(r.held("list-results", false), nil)
	r.release(r.held("list-connections", false), nil)
	h.sequence, h.next, h.results = 10, 10, []store.Result{{ID: 10, Kind: "note", Content: "result 10"}}
	r.log = append(r.log, "the store at 10")
	r.step("an answered poll", r.poll(), "")
	r.open("Results")
	r.release(r.held("list-results", false), nil)
	h.replace(10, false)
	h.sequence, h.next, h.results = 10, 10, []store.Result{{ID: 23, Kind: "note", Content: "result 23"}}
	r.log = append(r.log, "the store replaced at 10")
	r.release(r.held("snapshot", false), nil)
	if r.confirmed != 1 || !r.confirm || ids(r.m.results) != "[10]" {
		t.Fatalf("the harness expected %d snapshots to owe a confirmation, owed %t, results %s; want 1, owed, [10] kept\n%s", r.confirmed, r.confirm, ids(r.m.results), strings.Join(r.log, "\n"))
	}
	r.release(r.held("snapshot", false), locked)
	if !r.confirm || !r.m.reads.confirm {
		t.Fatalf("a rejected confirmation stopped being owed (harness %t, client %t)", r.confirm, r.m.reads.confirm)
	}
	r.settle(func(int) int { return 0 })
	if r.stale[pieceResults] {
		t.Fatalf("the harness excluded the results as stale\n%s", strings.Join(r.log, "\n"))
	}
	if diff := r.differences(); diff != "" {
		t.Fatalf("after settling:\n%s\nschedule:\n%s", diff, strings.Join(r.log, "\n"))
	}
}
