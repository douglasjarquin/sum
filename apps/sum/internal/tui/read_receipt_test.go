package tui

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the thirteenth independent review of
// the ordered reads, and neighbors of each, on the model alone, with
// storeHost standing in for the host and each answer read when the test
// says.

// driven is a client a test drives one message at a time, against h.
type driven struct {
	t *testing.T
	h *storeHost
	m model
}

// drivenClient is a client that has applied h's snapshot.
func drivenClient(t *testing.T, h *storeHost) *driven {
	t.Helper()
	d := &driven{t: t, h: h, m: readsClient()}
	d.m.socket, d.m.width = "", 100
	next, cmd := d.m.snapshot()
	d.answerAll(d.run(next, cmd))
	return d
}

// run takes next as the client and returns the requests cmd sends.
func (d *driven) run(next model, cmd tea.Cmd) []response {
	d.m = next
	return sentBy(cmd)
}

// deliver delivers msg and returns the requests the client sends in reply.
func (d *driven) deliver(msg tea.Msg) []response {
	next, cmd := d.m.Update(msg)
	return d.run(next.(model), cmd)
}

// answerAll answers each request, read when it is delivered, and every
// request sent in reply, and returns how many were snapshots.
func (d *driven) answerAll(sent []response) int {
	snapshots := 0
	for range 64 {
		if len(sent) == 0 {
			return snapshots
		}
		if sent[0].command == "snapshot" {
			snapshots++
		}
		sent = append(sent[1:], d.deliver(d.h.answer(sent[0], ""))...)
	}
	d.t.Fatal("the client kept sending requests")
	return snapshots
}

// cursorPolls delivers count polls from the client's own cursor, answering
// everything each sends, and returns how many snapshots were answered.
func (d *driven) cursorPolls(count int) int {
	snapshots := 0
	for range count {
		snapshots += d.answerAll(d.deliver(d.h.poll(d.m)))
	}
	settled(d.t, d.m)
	return snapshots
}

// sentRequest is the request of command among sent.
func sentRequest(t *testing.T, sent []response, command string) response {
	t.Helper()
	index := slices.IndexFunc(sent, func(req response) bool { return req.command == command })
	if index < 0 {
		t.Fatalf("setup: want a %s request, the client sent %d others", command, len(sent))
	}
	return sent[index]
}

// Review 13 finding P2 1, the reviewer's seven-step Results schedule, the
// same ordering for the board, and an item written into a kept list, as on
// main: an answer read before a store change and delivered between the
// send and the answer of a snapshot that waits keeps a piece the snapshot
// does not replace, because what replaced it last while the snapshot
// waited was another answer. What stays is what that late answer wrote, so
// the snapshot holds the cursor where the late answer was read, and the
// next poll's snapshot shows the change. One more snapshot settles it.
func TestAWaitedSnapshotHoldsTheCursorForWhatArrivesBeforeIt(t *testing.T) {
	for _, schedule := range []struct {
		name string
		// open is the surface whose read is held and then read again;
		// command is that read; commit changes the host at sequence 2;
		// shown is what the client shows of it.
		open, command string
		commit        func(h *storeHost)
		shown         func(m model) string
	}{
		{"Results", "Results", "list-results",
			func(h *storeHost) {
				h.results = append([]store.Result{{ID: 2, Kind: "note", Content: "result 2"}}, h.results...)
			},
			func(m model) string { return fmt.Sprint(sortedResults(m.results)) }},
		{"Board", "Tasks", "board",
			func(h *storeHost) {
				h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: 2, Title: "task 2", Lifecycle: "open", Group: store.GroupWaiting})
			},
			func(m model) string { return fmt.Sprint(sortedTasks(m.board)) }},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			h := &storeHost{sequence: 1, next: 2, results: []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}, tasks: []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}}, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			d := drivenClient(t, h)
			// 1. Open the surface and hold its answer, read at 1.
			first := h.answer(sentRequest(t, d.run(d.m.gotoSurface(schedule.open)), schedule.command), "")
			// 2. Open Connections, answer its provider questions, hold its list.
			sent := d.run(d.m.gotoSurface("Connections"))
			list := sentRequest(t, sent, "list-connections")
			d.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
			// 3. The store changes at 2; the poll's snapshot waits for the slot.
			h.sequence = 2
			schedule.commit(h)
			if sent := d.deliver(h.poll(d.m)); len(sent) != 0 || !d.m.reads.wanted[readSnapshot] {
				t.Fatalf("setup: the poll's snapshot did not wait (sent %d, reads %+v)", len(sent), d.m.reads)
			}
			// 4. Open the surface again and answer it at 2.
			d.answerAll(d.run(d.m.gotoSurface(schedule.open)))
			want := schedule.shown(d.m)
			// 5. Release the list; the snapshot is sent and held.
			waited := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
			// 6. The first answer, read at 1, arrives, then the snapshot at 2.
			d.deliver(first)
			stale := schedule.shown(d.m)
			if d.deliver(h.answer(waited, "")); d.m.sequence != 1 || schedule.shown(d.m) != stale {
				t.Fatalf("the snapshot that waited left sequence %d showing %s; want what arrived before it, %s, at 1", d.m.sequence, schedule.shown(d.m), stale)
			}
			// 7. Four polls from the client's own cursor.
			if snapshots := d.cursorPolls(4); d.m.sequence != 2 || schedule.shown(d.m) != want || snapshots != 1 {
				t.Fatalf("after the polls: sequence %d showing %s, want %s at 2; %d snapshots", d.m.sequence, schedule.shown(d.m), want, snapshots)
			}
		})
	}

	// A routine inspection read at 1 and delivered after the snapshot is
	// sent is upserted into the Routines list the snapshot keeps; the
	// snapshot holds the cursor where the inspection was read.
	t.Run("AnItemOverAKeptList", func(t *testing.T) {
		h := &storeHost{sequence: 1, next: 1, routines: []store.RoutineView{routineView("rt_a", "active")}, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
		d := drivenClient(t, h)
		typed, cmd := typeCommand(t, d.m, "/routine-inspect rt_a")
		inspection := h.answer(sentRequest(t, d.run(typed, cmd), "routine-inspect"), "rt_a")
		sent := d.run(d.m.gotoSurface("Connections"))
		list := sentRequest(t, sent, "list-connections")
		d.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
		h.sequence, h.routines = 2, []store.RoutineView{routineView("rt_a", "paused")}
		if sent := d.deliver(h.poll(d.m)); len(sent) != 0 {
			t.Fatalf("setup: the poll's snapshot did not wait (sent %d)", len(sent))
		}
		d.answerAll(d.run(d.m.gotoSurface("Routines")))
		waited := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
		if d.deliver(inspection); routineStates(d.m) != "rt_a=active" {
			t.Fatalf("setup: the late inspection shows %q", routineStates(d.m))
		}
		if d.deliver(h.answer(waited, "")); d.m.sequence != 1 || routineStates(d.m) != "rt_a=active" {
			t.Fatalf("the snapshot that waited moved the cursor to %d past the inspection read at 1 (routines %q)", d.m.sequence, routineStates(d.m))
		}
		if snapshots := d.cursorPolls(4); d.m.sequence != 2 || routineStates(d.m) != "rt_a=paused" || snapshots != 1 {
			t.Fatalf("after the polls: sequence %d routines %q, %d snapshots", d.m.sequence, routineStates(d.m), snapshots)
		}
	})

	// What stays is what the last whole write shows: an older answer that a
	// newer one replaced before the snapshot arrived holds nothing back, so
	// the snapshot moves the cursor to its own position and no poll takes
	// another.
	t.Run("AnOlderAnswerReplacedBeforeTheSnapshot", func(t *testing.T) {
		h := &storeHost{sequence: 1, next: 2, results: []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
		d := drivenClient(t, h)
		first := h.answer(sentRequest(t, d.run(d.m.gotoSurface("Results")), "list-results"), "")
		sent := d.run(d.m.gotoSurface("Connections"))
		list := sentRequest(t, sent, "list-connections")
		d.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
		h.sequence, h.results = 2, append([]store.Result{{ID: 2, Kind: "note", Content: "result 2"}}, h.results...)
		d.deliver(h.poll(d.m))
		d.answerAll(d.run(d.m.gotoSurface("Results")))
		waited := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
		d.deliver(first)
		d.answerAll(d.run(d.m.gotoSurface("Results")))
		if d.deliver(h.answer(waited, "")); d.m.sequence != 2 || len(d.m.results) != 2 {
			t.Fatalf("the snapshot that waited left sequence %d results %v", d.m.sequence, sortedResults(d.m.results))
		}
		if snapshots := d.cursorPolls(4); d.m.sequence != 2 || len(d.m.results) != 2 || snapshots != 0 {
			t.Fatalf("after the polls: sequence %d results %v, %d snapshots", d.m.sequence, sortedResults(d.m.results), snapshots)
		}
	})
}

// answerPieces is the one table of what each answer to a connection read
// replaces. Each row changes one thing about the answer: its kind, its
// error, its snapshot's position against the one shown, and each list or
// board a snapshot may carry.
func TestEachAnswerReplacesOnlyItsOwnPieces(t *testing.T) {
	set := func(ps ...piece) pieces {
		var out pieces
		for _, p := range ps {
			out |= 1 << p
		}
		return out
	}
	always := set(pieceNotice, pieceTaskGroup)
	snapshotted := set(pieceNotice, pieceTaskGroup, pieceDecisionPage, pieceMemory, pieceQuestions, pieceRoutines)
	snapshot := func(sequence int64, fill func(*store.Snapshot)) response {
		s := &store.Snapshot{Sequence: sequence}
		if fill != nil {
			fill(s)
		}
		return response{command: "snapshot", value: protocol.Response{Snapshot: s}}
	}
	carried := &store.Snapshot{Sequence: 5, Results: []store.Result{}, Board: &store.Board{}}
	for _, c := range []struct {
		name string
		msg  response
		want pieces
	}{
		{"SnapshotCarryingNoOptionalList", snapshot(5, nil), snapshotted},
		{"SnapshotAsOldAsTheOneShown", snapshot(4, nil), snapshotted},
		{"SnapshotOlderThanTheOneShown", snapshot(3, nil), always},
		{"SnapshotCarryingResults", snapshot(5, func(s *store.Snapshot) { s.Results = []store.Result{} }), snapshotted | set(pieceResults)},
		{"SnapshotCarryingSkills", snapshot(5, func(s *store.Snapshot) { s.SkillSources = []store.SkillSource{} }), snapshotted | set(pieceSkills)},
		{"SnapshotCarryingProjects", snapshot(5, func(s *store.Snapshot) { s.Projects = []store.Project{} }), snapshotted | set(pieceProjects)},
		{"SnapshotCarryingViews", snapshot(5, func(s *store.Snapshot) { s.Views = []store.View{} }), snapshotted | set(pieceViews)},
		{"SnapshotCarryingABoard", snapshot(5, func(s *store.Snapshot) { s.Board = &store.Board{} }), snapshotted | set(pieceBoard)},
		{"SnapshotWithNoProjection", response{command: "snapshot"}, always},
		{"SnapshotRejected", response{command: "snapshot", err: &protocol.Rejection{Message: "database is locked"}}, set(pieceNotice)},
		{"SnapshotUnableToReachTheHost", response{command: "snapshot", err: errors.New("connection refused")}, set(pieceNotice)},
		{"ConnectionList", response{command: "list-connections", value: protocol.Response{Connections: []store.Connection{}}}, always},
		{"ConnectionListCarryingASnapshot", response{command: "list-connections", value: protocol.Response{Snapshot: carried}}, always},
		{"Inspection", response{command: "inspect-connection", value: protocol.Response{Connection: &store.Connection{ConnectionID: "cn_a"}}}, always},
		{"InspectionCarryingASnapshot", response{command: "inspect-connection", value: protocol.Response{Snapshot: carried}}, always},
		{"GrantList", response{command: "list-connection-grants", value: protocol.Response{ConnectionGrants: []store.ConnectionGrant{}}}, always},
		{"GrantListCarryingASnapshot", response{command: "list-connection-grants", value: protocol.Response{Snapshot: carried}}, always},
		{"ListRejected", response{command: "list-connections", err: &protocol.Rejection{Message: "database is locked"}}, set(pieceNotice)},
		{"GrantListUnableToReachTheHost", response{command: "list-connection-grants", err: errors.New("connection refused")}, set(pieceNotice)},
	} {
		if got := answerPieces(c.msg, 4); got != c.want {
			t.Errorf("%s: replaces %b, want %b", c.name, got, c.want)
		}
	}
}
