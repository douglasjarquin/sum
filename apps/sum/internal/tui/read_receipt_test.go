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

// These tests follow the schedules of the thirteenth and fourteenth
// independent reviews of the ordered reads, and neighbors of each, on the
// model alone, with storeHost standing in for the host and each answer read
// when the test says.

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
		// The client's own read of a view reads the view its results show.
		subject := map[bool]string{true: d.m.choice.name}[sent[0].own]
		sent = append(sent[1:], d.deliver(d.h.answer(sent[0], subject))...)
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

// keptSchedule is one schedule of review 14's finding and its neighbors:
// an answer read before a store change, the old answer, and an answer read
// after it, the fresh one, both written while a snapshot waits, with the
// old one delivered after the snapshot is sent.
type keptSchedule struct {
	// kind is Results, Tasks or Routines: for Routines the old answer is a
	// routine inspection and the fresh one the Routines list. view makes
	// the fresh Results answer the summaries view's.
	kind string
	view bool
	// cursor places the cursor shown when the snapshot arrives against
	// the sequence the old answer is known to include: Above (the
	// reviewer's seven steps), Equal, or Below.
	cursor string
	// ending is how the snapshot ends: Stale delivers the old answer last
	// before the snapshot's, Fresh reads the fresh answer again after the
	// old one, Newer does so after the host has read the snapshot and the
	// store has changed again, and Rejected and Lost fail the snapshot.
	ending string
}

func (s keptSchedule) name() string {
	name := s.kind
	if s.view {
		name += "View"
	}
	return name + "/" + s.cursor + "/" + s.ending
}

// change makes the next store change, at sequence h.sequence+1, to the
// schedule's kind: a summary result, a waiting task, or rt_a paused at an
// even sequence and active at an odd one beside a new routine.
func (s keptSchedule) change(h *storeHost) {
	h.sequence++
	id := h.sequence
	switch s.kind {
	case "Results":
		h.results = append([]store.Result{{ID: id, Kind: "summary", Content: fmt.Sprint("result ", id)}}, h.results...)
	case "Tasks":
		h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: id, Title: fmt.Sprint("task ", id), Lifecycle: "open", Group: store.GroupWaiting})
	case "Routines":
		state := map[bool]string{true: "paused", false: "active"}[id%2 == 0]
		h.routines = append([]store.RoutineView{routineView("rt_a", state)}, append(slices.Clone(h.routines[1:]), routineView(fmt.Sprint("rt_", id), "active"))...)
	}
}

// shown is what the client shows of the schedule's kind.
func (s keptSchedule) shown(m model) string {
	switch s.kind {
	case "Results":
		return fmt.Sprint(sortedResults(m.results))
	case "Tasks":
		return fmt.Sprint(sortedTasks(m.board))
	}
	return fmt.Sprint(sortedRoutines(m.routines))
}

// hosted is what a snapshot of h shows of the schedule's kind, or, with
// view, what the summaries view shows of h's results.
func (s keptSchedule) hosted(h *storeHost, view bool) string {
	if view {
		return fmt.Sprint(sortedResults(h.summaries()))
	}
	return s.shown(shownBy(h.snapshot()))
}

// old sends the old answer's request, and the host reads it now.
func (s keptSchedule) old(d *driven) response {
	if s.kind == "Routines" {
		typed, cmd := typeCommand(d.t, d.m, "/routine-inspect rt_a")
		return d.h.answer(sentRequest(d.t, d.run(typed, cmd), "routine-inspect"), "rt_a")
	}
	return d.h.answer(sentRequest(d.t, d.run(d.m.gotoSurface(s.kind)), map[string]string{"Results": "list-results", "Tasks": "board"}[s.kind]), "")
}

// fresh reads the fresh answer and applies it.
func (s keptSchedule) fresh(d *driven) {
	if s.view {
		typed, cmd := typeCommand(d.t, d.m, "/view-open summaries")
		d.answerAll(d.run(typed, cmd))
		return
	}
	d.answerAll(d.run(d.m.gotoSurface(s.kind)))
}

// run drives the schedule and checks what the client shows after the
// snapshot and after four polls from its own cursor.
func (s keptSchedule) run(t *testing.T) {
	h := &storeHost{sequence: 1, next: 1, results: []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}, tasks: []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}}, routines: []store.RoutineView{routineView("rt_a", "active")}, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, views: openable()}
	d := drivenClient(t, h)
	connections := func() response {
		sent := d.run(d.m.gotoSurface("Connections"))
		d.deliver(h.answer(sentRequest(t, sent, "list-provider-questions"), ""))
		return sentRequest(t, sent, "list-connections")
	}
	waits := func(sent []response) {
		t.Helper()
		if len(sent) != 0 || !d.m.reads.wanted[readSnapshot] {
			t.Fatalf("setup: the snapshot did not wait (sent %d, reads %+v)", len(sent), d.m.reads)
		}
	}
	var old, list response
	switch s.cursor {
	case "Above":
		// 1. Open the surface, read at 1, and hold the answer. 2. The
		// store changes; the poll's snapshot shows it. 3. Open
		// Connections and hold its list. 4. Open Thread: its snapshot
		// waits. 5. Read the surface again.
		old = s.old(d)
		s.change(h)
		d.answerAll(d.deliver(h.poll(d.m)))
		list = connections()
		waits(d.run(d.m.gotoSurface("Thread")))
		s.fresh(d)
	case "Equal":
		old = s.old(d)
		list = connections()
		s.change(h)
		waits(d.deliver(h.poll(d.m)))
		s.fresh(d)
	case "Below":
		list = connections()
		s.change(h)
		waits(d.deliver(h.poll(d.m)))
		old = s.old(d)
		s.change(h)
		waits(d.deliver(h.poll(d.m)))
		s.fresh(d)
	}
	// 6. Release the list, so the snapshot is sent; deliver the old answer
	// and then the snapshot's.
	waited := sentRequest(t, d.deliver(h.answer(list, "")), "snapshot")
	answer := h.answer(waited, "")
	d.deliver(old)
	stale := s.shown(d.m)
	switch s.ending {
	case "Fresh":
		s.fresh(d)
	case "Newer":
		s.change(h)
		s.fresh(d)
	default:
		answer = h.answer(waited, "")
	}
	before := d.m.sequence
	switch s.ending {
	case "Rejected":
		answer.err, answer.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
	case "Lost":
		answer.err, answer.value = errors.New("connection refused"), protocol.Response{}
	}
	d.answerAll(d.deliver(answer))
	// What the client shows at the end: the host's list, or, while the
	// operator's latest choice of results is the summaries view, the host's
	// evaluation of that view, which each snapshot reads again (main
	// replaces the view with the snapshot's results, or the old list's,
	// instead); except after a rejected snapshot with nothing newer to
	// report, where main keeps the old answer it applied last too.
	final, snapshots := s.hosted(h, s.view && (s.ending == "Fresh" || s.ending == "Newer")), 1
	// A fresh answer sent after the snapshot, knowing exactly its sequence,
	// may have been read before or after it, so the snapshot sets the
	// cursor one below its sequence, and the next poll reports that update
	// and takes a snapshot, unless the results are a view's, which the
	// snapshot does not install.
	unsure := !s.view && (s.ending == "Fresh" || s.ending == "Newer")
	switch {
	case s.ending == "Stale" || s.ending == "Fresh":
		want, cursor := s.hosted(h, s.view), h.sequence
		if unsure {
			cursor = h.sequence - 1
		}
		if d.m.sequence != cursor || s.shown(d.m) != want {
			t.Fatalf("after the snapshot that waited: sequence %d showing %s; want %s at %d", d.m.sequence, s.shown(d.m), want, cursor)
		}
		final, snapshots = want, map[bool]int{true: 1}[unsure]
	case s.ending == "Newer":
		// The fresh answer, read after the snapshot, stays; the next poll
		// reports the change it shows, as on main.
		cursor := h.sequence - 1
		if unsure {
			cursor = h.sequence - 2
		}
		if want := s.hosted(h, s.view); d.m.sequence != cursor || s.shown(d.m) != want {
			t.Fatalf("after the snapshot that waited: sequence %d showing %s; want %s at %d", d.m.sequence, s.shown(d.m), want, cursor)
		}
	case d.m.sequence != before || s.shown(d.m) != stale:
		t.Fatalf("after the failed snapshot: sequence %d showing %s; want %s at %d", d.m.sequence, s.shown(d.m), stale, before)
	case s.ending == "Rejected" && before == h.sequence:
		final, snapshots = stale, 0
	}
	// 7. Four polls from the client's own cursor.
	if got := d.cursorPolls(4); d.m.sequence != h.sequence || s.shown(d.m) != final || got != snapshots {
		t.Fatalf("after the polls: sequence %d showing %s, %d snapshots; want %s at %d, %d snapshots", d.m.sequence, s.shown(d.m), got, final, h.sequence, snapshots)
	}
}

// Review 14 finding P2, the reviewer's seven steps for Results, Tasks, and
// an old routine inspection over a fresh Routines list, as on main: an
// answer read before a store change and delivered after a waited snapshot
// is sent leaves what is shown known to include only the sequence it was
// read at. The snapshot replaces it with its own list at once, whether the
// cursor was above, equal to or below that sequence, and no poll takes
// another snapshot. Neighbors: a fresh answer read again after the old one
// is kept, and one read after the host read the snapshot shows what is
// newer at once; sent after the snapshot knowing exactly its sequence,
// either sets the cursor one below that sequence, whatever the cursor
// was, so a poll takes one more snapshot, which for the one read after
// the host read the snapshot it takes anyway (review 19 finding P2 1); a rejected snapshot leaves the old
// answer, as main does, until a poll reports something newer; a lost one
// leaves it until the recovery snapshot; and a saved view opened while the
// snapshot waits stays: the old Results list answers an earlier choice of
// results and changes nothing, and the snapshot leaves the view, which is
// read again.
func TestAWaitedSnapshotKeepsOnlyWhatIsKnownToBeAsNew(t *testing.T) {
	var schedules []keptSchedule
	for _, kind := range []string{"Results", "Tasks", "Routines"} {
		for _, cursor := range []string{"Above", "Equal", "Below"} {
			for _, ending := range []string{"Stale", "Fresh", "Newer", "Rejected", "Lost"} {
				schedules = append(schedules, keptSchedule{kind: kind, cursor: cursor, ending: ending})
			}
		}
	}
	for _, cursor := range []string{"Above", "Equal", "Below"} {
		for _, ending := range []string{"Stale", "Fresh", "Newer"} {
			schedules = append(schedules, keptSchedule{kind: "Results", view: true, cursor: cursor, ending: ending})
		}
	}
	for _, schedule := range schedules {
		t.Run(schedule.name(), schedule.run)
	}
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
