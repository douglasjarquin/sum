package tui

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the ninth independent review of the
// ordered reads, on the model alone, with readHost standing in for the host.
// Main sends every read when it is asked for. The client sends one at a
// time, so a read can wait for the slot; rule 9 makes that wait change
// nothing main would show, and each schedule ends as it does on main.

var (
	waitSummary = store.Result{ID: 1, Kind: "summary", Content: "a summary"}
	waitNote    = store.Result{ID: 2, Kind: "note", Content: "a note"}
	waitTask    = store.WorkTask{ID: 1, Title: "a waiting task", Lifecycle: "waiting", Group: store.GroupWaiting}
)

// resultIDs lists the IDs of results, in order.
func resultIDs(results []store.Result) []int64 {
	var out []int64
	for _, result := range results {
		out = append(out, result.ID)
	}
	return out
}

// heldBackgroundList leaves a background list in flight: a typed list is
// rejected, so the next poll reads the failed rows.
func heldBackgroundList(t *testing.T, h *readHost, m model) model {
	t.Helper()
	h.fail["list-connections"] = &protocol.Rejection{Message: "database is locked"}
	m, _ = typeCommand(t, m, "/connections")
	m = h.serve(t, m)
	delete(h.fail, "list-connections")
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readList || m.reads.inFlightOrigin != readBackground {
		t.Fatalf("setup: the poll did not read the failed rows in the background (reads %+v)", m.reads)
	}
	return m
}

// heldOpenedList leaves the list opening Connections asks for in flight,
// a read main sends too.
func heldOpenedList(t *testing.T, m model) model {
	t.Helper()
	m, _ = m.gotoSurface("Connections")
	m = update(t, m, response{command: "list-provider-questions"})
	if !m.reads.inFlight || m.reads.inFlightKind != readList || m.reads.inFlightOrigin == readBackground {
		t.Fatalf("setup: opening Connections did not send its list (reads %+v)", m.reads)
	}
	return m
}

// snapshotWentFirst checks that the snapshot an update asked for went
// before the background list in flight, which is wanted again.
func snapshotWentFirst(t *testing.T, m model) {
	t.Helper()
	if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || !m.reads.wanted[readList] || m.reads.origin[readList] != readBackground {
		t.Fatalf("the snapshot did not go before the background list, wanted again (reads %+v)", m.reads)
	}
}

// openSummaries opens the summaries view, which shows summary 1 only. Its
// request is sent with the store sequence the client knows.
func openSummaries(t *testing.T, m model) model {
	t.Helper()
	m, _ = typeCommand(t, m, "/view-open summaries")
	return update(t, m, answering(m, response{command: "open-view", interactive: true, known: m.known, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{waitSummary}}}))
}

// advanceAndPoll moves the host to sequence 2 and delivers the poll that
// reports it.
func advanceAndPoll(t *testing.T, h *readHost, m model) model {
	t.Helper()
	h.sequence = 2
	return update(t, m, h.poll(m))
}

// Review 9 finding P2 1, the reviewer's TestIdleQueued and TestDelayedView,
// as on main: a snapshot asked for while a list is in flight never replaces
// the results of a view opened before that list is answered. Behind a
// background read, which main never sends, the snapshot is sent at once and
// the background read is abandoned; behind a list main sends too, the
// snapshot waits, and its answer keeps the view's results.
func TestASnapshotAskedForWhileAListIsInFlightKeepsALaterView(t *testing.T) {
	for _, hold := range []string{"BackgroundList", "OpenedList"} {
		t.Run(hold, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.results = []store.Result{waitSummary, waitNote}
			m := readsClientOn(t, h, "cn_a")
			var held response
			if hold == "BackgroundList" {
				m = heldBackgroundList(t, h, m)
				held = h.answer(t, m)
				m = advanceAndPoll(t, h, m)
				snapshotWentFirst(t, m)
				m = update(t, m, h.answer(t, m))
			} else {
				m = heldOpenedList(t, m)
				held = h.answer(t, m)
				if m = advanceAndPoll(t, h, m); m.reads.inFlightKind != readList || !m.reads.wanted[readSnapshot] {
					t.Fatalf("setup: the snapshot is not waiting behind the list (reads %+v)", m.reads)
				}
			}
			m = openSummaries(t, m)
			m = h.serve(t, update(t, m, held))
			settled(t, m)
			m.surface = "Results"
			filtered := func(m model) bool {
				return m.view != nil && m.view.KindFilter == "summary" && slices.Equal(resultIDs(m.results), []int64{1}) && !strings.Contains(m.View().Content, waitNote.Content)
			}
			if !filtered(m) || m.sequence != 2 {
				t.Fatalf("after the list: sequence %d view %+v results %v", m.sequence, m.view, resultIDs(m.results))
			}
			for poll := range 3 {
				if m = quietPoll(t, h, m); !filtered(m) {
					t.Fatalf("poll %d replaced the view's results: %v\n%s", poll+1, resultIDs(m.results), m.View().Content)
				}
			}
		})
	}
}

// Review 9 finding P2 1, for the focused task group, as on main: a snapshot
// asked for while a list is in flight never moves a group the operator
// focuses before that list is answered, here an empty Backlog. Behind the
// background list the snapshot is sent at once; behind a list main sends
// too, which the host rejects, so it reconciles nothing, the snapshot
// waits and keeps both the focus and the rejection's notice.
func TestASnapshotAskedForWhileAListIsInFlightKeepsALaterFocus(t *testing.T) {
	for _, hold := range []string{"BackgroundList", "RejectedOpenedList"} {
		t.Run(hold, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.board = &store.Board{Waiting: []store.WorkTask{waitTask}}
			m := readsClientOn(t, h, "cn_a")
			m.width = 100
			var held response
			if hold == "BackgroundList" {
				m = heldBackgroundList(t, h, m)
				held = h.answer(t, m)
			} else {
				m = heldOpenedList(t, m)
				held = h.answer(t, m)
				held.err, held.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
			}
			m, _ = m.gotoSurface("Tasks")
			m = update(t, m, response{command: "board", value: protocol.Response{Board: h.board}})
			if m = advanceAndPoll(t, h, m); hold == "BackgroundList" {
				snapshotWentFirst(t, m)
				m = h.serve(t, m)
			} else if m.reads.inFlightKind != readList || !m.reads.wanted[readSnapshot] {
				t.Fatalf("setup: the snapshot is not waiting behind the list (reads %+v)", m.reads)
			}
			if m = update(t, m, letter("l")); m.taskGroup != store.GroupBacklog {
				t.Fatalf("setup: l focused %q", m.taskGroup)
			}
			m = h.serve(t, update(t, m, held))
			settled(t, m)
			focused := func(m model) bool {
				return m.taskGroup == store.GroupBacklog && strings.Contains(m.View().Content, "focused group Backlog (0)")
			}
			if !focused(m) || m.sequence != 2 {
				t.Fatalf("after the list: sequence %d group %q\n%s", m.sequence, m.taskGroup, m.View().Content)
			}
			if held.err != nil && m.notice != held.err.Error() {
				t.Fatalf("the snapshot that waited replaced the rejection's notice with %q", m.notice)
			}
			for poll := range 3 {
				if m = quietPoll(t, h, m); !focused(m) {
					t.Fatalf("poll %d moved the focused group to %q", poll+1, m.taskGroup)
				}
			}
			if m = update(t, m, letter("l")); m.taskGroup != store.GroupQueued {
				t.Fatalf("the next l focused %q, not Queued", m.taskGroup)
			}
		})
	}
}

// Review 9 finding P2 1, for the notice, as on main: a snapshot asked for
// while a list is in flight never clears a notice an answer sets before
// that list is answered. Behind the background list the snapshot is sent
// at once and a pause the host rejects sets the notice; behind a list main
// sends too, the list's own rejection sets it and the snapshot waits.
func TestASnapshotAskedForWhileAListIsInFlightKeepsALaterNotice(t *testing.T) {
	for _, hold := range []string{"BackgroundList", "RejectedOpenedList"} {
		t.Run(hold, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			m := readsClientOn(t, h, "cn_a")
			var held response
			want := "database is locked"
			if hold == "BackgroundList" {
				m = heldBackgroundList(t, h, m)
				held = h.answer(t, m)
				m = advanceAndPoll(t, h, m)
				snapshotWentFirst(t, m)
				m = h.serve(t, m)
				want = "pause rejected"
				m, _ = typeCommand(t, m, "/connection-pause cn_a")
				m = update(t, m, response{command: "pause-connection", connectionID: "cn_a", mutation: true, interactive: true, err: &protocol.Rejection{Message: want}})
			} else {
				m = heldOpenedList(t, m)
				held = h.answer(t, m)
				held.err, held.value = &protocol.Rejection{Message: want}, protocol.Response{}
				m = advanceAndPoll(t, h, m)
			}
			m = h.serve(t, update(t, m, held))
			settled(t, m)
			if m.notice != want || m.sequence != 2 {
				t.Fatalf("after the list: sequence %d notice %q, not %q", m.sequence, m.notice, want)
			}
			for poll := range 3 {
				if m = quietPoll(t, h, m); m.notice != want {
					t.Fatalf("poll %d replaced the notice with %q", poll+1, m.notice)
				}
			}
		})
	}
}

// Review 9 finding P2 2, the reviewer's TestGrantAfterLoss, as on main:
// Enter on a connection sends its inspection, held here, and asks for its
// grant list, which main sends at once. A pause whose acknowledgement is
// lost and the inspection's closed socket lose the host; the grant list,
// asked for before the loss, is dropped as failed instead of being sent
// after it, so the next poll takes the recovery snapshot, which resolves
// the lost acknowledgement and reads the grants again.
func TestAGrantListAskedForBeforeALossIsNotSentAfterIt(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m, _ = m.wantRead(readInspection, "cn_a")
	m, _ = m.wantRead(readGrants, "cn_a")
	held := h.answer(t, m)
	if held.command != "inspect-connection" || !m.reads.wanted[readGrants] {
		t.Fatalf("setup: the grant list is not waiting behind the inspection (reads %+v)", m.reads)
	}
	m = lostAck(t, m, "cn_a")
	if m.reads.wanted[readGrants] || !m.reads.grantsFailed {
		t.Fatalf("the grant list asked for before the loss was kept (reads %+v)", m.reads)
	}
	held.err = errors.New("write unix host.sock: use of closed network connection")
	if m = update(t, m, held); m.reads.inFlight || !strings.Contains(headerLine(m), "OFFLINE") || m.detachedMutation == "" {
		t.Fatalf("after the inspection's closed socket: header %q detached %q (reads %+v)", headerLine(m), m.detachedMutation, m.reads)
	}
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("the reconnection asked for no recovery snapshot (reads %+v)", m.reads)
	}
	m = h.serve(t, m)
	settled(t, m)
	if m.detachedMutation != "" || !strings.Contains(m.notice, "authoritative host projection resynchronized") || m.reads.grantsFailed {
		t.Fatalf("the recovery snapshot: detached %q notice %q (reads %+v)", m.detachedMutation, m.notice, m.reads)
	}
	for range 3 {
		m = quietPoll(t, h, m)
	}
}

// Review 9 finding P2 2, the reviewer's TestTransportThenList, as on main:
// with the recovery snapshot after a lost acknowledgement held, opening
// Connections asks for its list, which waits for the slot. The snapshot's
// closed socket loses the host again; the list, asked for before that loss,
// is dropped as failed, so the next poll takes another recovery snapshot,
// which resolves the lost acknowledgement.
func TestAListAskedForBeforeARecoverySnapshotFailsIsNotSentAfterIt(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m = lostAck(t, m, "cn_a")
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("setup: the reconnection asked for no snapshot (reads %+v)", m.reads)
	}
	held := h.answer(t, m)
	m, _ = m.gotoSurface("Connections")
	m = update(t, m, response{command: "list-provider-questions"})
	if !m.reads.wanted[readList] {
		t.Fatalf("setup: the list is not waiting behind the snapshot (reads %+v)", m.reads)
	}
	held.err, held.value = errors.New("write unix host.sock: use of closed network connection"), protocol.Response{}
	if m = update(t, m, held); m.reads.inFlight || m.reads.wanted[readList] || !m.reads.rowsFailed || !strings.Contains(headerLine(m), "OFFLINE") {
		t.Fatalf("the list asked for before the loss was kept or sent: header %q (reads %+v)", headerLine(m), m.reads)
	}
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("the next poll asked for no recovery snapshot (reads %+v)", m.reads)
	}
	m = h.serve(t, m)
	settled(t, m)
	if m.detachedMutation != "" || !strings.Contains(m.notice, "authoritative host projection resynchronized") || !strings.Contains(headerLine(m), " · connected") {
		t.Fatalf("the recovery snapshot: detached %q notice %q header %q", m.detachedMutation, m.notice, headerLine(m))
	}
}

// Review 9 finding P2 3, the reviewer's TestRejectedRecoveryThenList, as on
// main: with the reconnection's snapshot held, opening Connections asks for
// its list, which waits for the slot. The host rejects the snapshot; the
// list main sent at once was answered before that rejection there, so the
// list that waited leaves the rejection's notice shown, through polls with
// no update.
func TestAListThatWaitedBehindARejectedRecoverySnapshotKeepsItsNotice(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m = update(t, m, refused)
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("setup: the reconnection asked for no snapshot (reads %+v)", m.reads)
	}
	held := h.answer(t, m)
	m, _ = m.gotoSurface("Connections")
	m = update(t, m, response{command: "list-provider-questions"})
	held.err, held.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
	if m = update(t, m, held); m.notice != "database is locked" || !m.reads.inFlight || m.reads.inFlightKind != readList {
		t.Fatalf("setup: the rejection: notice %q (reads %+v)", m.notice, m.reads)
	}
	m = h.serve(t, m)
	settled(t, m)
	if m.notice != "database is locked" || !strings.Contains(headerLine(m), " · connected") {
		t.Fatalf("the list that waited: notice %q header %q", m.notice, headerLine(m))
	}
	for poll := range 3 {
		if m = quietPoll(t, h, m); m.notice != "database is locked" {
			t.Fatalf("poll %d replaced the rejection's notice with %q", poll+1, m.notice)
		}
	}
}

// Rule 9's classification of what a snapshot writes: each field either
// advances with every snapshot, is a selection reconcileSelections derives
// from the rest, or is kept. The operator's decision page, focused group
// and the notice stay when written while the snapshot waited to be sent;
// every list, board or item it carries stays when an answer wrote it after
// the snapshot was sent, and so does every selection in it, even when the
// snapshot starts a new store history. A field applySnapshot comes to
// write that is none of these fails here, and so does a kept field the
// test no longer sees written. The choice of results records the newest
// results a snapshot installs (results.go), so it goes with them.
func TestEveryFieldASnapshotWritesAdvancesIsDerivedOrIsKept(t *testing.T) {
	advance := []string{"sequence", "known", "threadID", "threadRevision", "engineConfigured", "messages", "attempts", "decisions", "connections", "credentialStates", "results", "resultsTruncated", "choice", "memory", "skills", "projects", "views", "questions", "routines", "board"}
	derived := []string{"activeProject", "selectedTaskID", "taskGroup", "selectedDecisionID", "selectedQuestionID", "selectedResultID", "selectedRoutineID", "selectedViewName", "selectedViewActionIndex", "selectedViewRowKey", "selectedMemoryKey", "selectedSkillName", "selectedConnectionID"}
	kept := []string{"decisionPage"}

	before := readsClient()
	before.width = 100
	before.sequence, before.threadID, before.threadRevision = 1, 1, 1
	before.messages = []store.Message{{ID: 1, Text: "earlier"}}
	before.attempts = []store.Attempt{{ID: 1, MessageID: 1, State: "done"}}
	before.decisions = []store.Decision{{ID: 1, Revision: 1, Name: "earlier"}}
	before.decisionPage = 2
	before.connections = []store.Connection{row("cn_a", "ae_1", "active", "ready")}
	before.credentialStates = map[string]string{"cn_a": "ready"}
	before = before.showResults([]store.Result{waitSummary}, false, nil)
	before.memory = []store.Memory{{Name: "earlier", Scope: "global"}}
	before.skills = []store.SkillSource{{Name: "earlier", Root: "/earlier"}}
	before.projects = []store.Project{{Name: "earlier", Root: "/earlier"}}
	before.views = []store.View{{Name: "summaries", KindFilter: "summary"}}
	before.questions = []store.ProviderQuestion{{QuestionID: "pq_earlier", ConnectionID: "cn_a"}}
	before.routines = []store.RoutineView{{Routine: store.Routine{RoutineID: "rt_earlier"}}}
	before.board = &store.Board{Backlog: []store.WorkTask{{ID: 2, Title: "a backlog task", Lifecycle: "backlog", Group: store.GroupBacklog}}}
	before.taskGroup, before.notice = store.GroupBacklog, "an earlier answer's notice"
	// What a snapshot never writes is set too, so a write that clears it shows.
	before.view, before.task, before.memoryItem = &before.views[0], &before.board.Backlog[0], &before.memory[0]
	before.routine, before.screen, before.detachedMutation = &before.routines[0], "a screen", "pause-connection was not acknowledged by the host"
	before = before.reconcileSelections()

	snapshot := store.Snapshot{
		ThreadID: 2, ThreadRevision: 2, Sequence: 2,
		Messages:          []store.Message{{ID: 2, Text: "later"}},
		Attempts:          []store.Attempt{{ID: 2, MessageID: 2, State: "running"}},
		Decisions:         []store.Decision{{ID: 2, Revision: 1, Name: "later"}},
		Memory:            []store.Memory{{Name: "later", Scope: "global"}},
		Connections:       []store.Connection{row("cn_b", "ae_1", "active", "ready")},
		ProviderQuestions: []store.ProviderQuestion{{QuestionID: "pq_later", ConnectionID: "cn_b"}},
		Routines:          []store.RoutineView{{Routine: store.Routine{RoutineID: "rt_later"}}},
		Board:             &store.Board{Waiting: []store.WorkTask{waitTask}},
		Results:           []store.Result{waitSummary, waitNote},
		ResultsTruncated:  true,
		Projects:          []store.Project{{Name: "later", Root: "/later"}},
		SkillSources:      []store.SkillSource{{Name: "later", Root: "/later"}},
		Views:             []store.View{{Name: "notes", KindFilter: "note"}},
	}
	after := before.applySnapshot(snapshot, true, before.history, 0).reconcileSelections()

	field := func(m model, name string) string {
		var b strings.Builder
		printValue(&b, reflect.ValueOf(m).FieldByName(name), map[uintptr]bool{})
		return b.String()
	}
	fields := reflect.TypeOf(before)
	var changed []string
	for i := range fields.NumField() {
		if name := fields.Field(i).Name; field(before, name) != field(after, name) {
			changed = append(changed, name)
		}
	}
	for _, name := range changed {
		// written is the record of writes kept reads.
		if name == "written" {
			continue
		}
		if !slices.Contains(advance, name) && !slices.Contains(derived, name) && !slices.Contains(kept, name) {
			t.Errorf("a snapshot writes %s, which is not classified", name)
		}
	}
	for _, name := range kept {
		if !slices.Contains(changed, name) {
			t.Errorf("the snapshot did not write %s, so the test does not check that it is kept", name)
		}
	}

	lists := []string{"results", "resultsTruncated", "choice", "memory", "skills", "projects", "views", "questions", "routines", "board"}
	operator := append(slices.Clone(kept), "taskGroup", "notice")
	same := func(when string, got model, want model, names []string) {
		t.Helper()
		for _, name := range names {
			if field(got, name) != field(want, name) {
				t.Errorf("%s: %s is %s, want %s", when, name, field(got, name), field(want, name))
			}
		}
	}
	written := func() (model, uint64) {
		m, at := before, before.written.count
		for p := range pieceKinds {
			m.written.wrote(p)
		}
		return m, at
	}
	for name, p := range keptPiece {
		m, at := written()
		waited, inFlight := m.kept(at, m.written.count), m.kept(at, at)
		if p < pieceResults && (!waited.has(p) || inFlight.has(p)) || p >= pieceResults && (waited.has(p) || !inFlight.has(p)) {
			t.Errorf("%s: kept while it waited %t, while it was in flight %t", name, waited.has(p), inFlight.has(p))
		}
	}
	apply := func(k pieces) model {
		m, _ := written()
		return m.applySnapshot(snapshot, true, m.history, k).reconcileSelections().keepWritten(before, k, false, false)
	}
	// Every piece written while the snapshot waited to be sent: the
	// operator's pieces are put back, and every list and board advances.
	m, at := written()
	waited := apply(m.kept(at, m.written.count))
	same("written while it waited", waited, before, operator)
	same("written while it waited", waited, after, append(slices.Clone(advance), slices.DeleteFunc(slices.Clone(derived), func(name string) bool { return name == "taskGroup" })...))
	// Every piece written after it was sent: every list, board and item
	// stays, with every selection in it, and the rest advances, whether or
	// not the snapshot starts a new store history.
	inFlight := apply(m.kept(at, at))
	ofDecisionsOrRows := []string{"selectedDecisionID", "selectedConnectionID"}
	inLists := slices.DeleteFunc(slices.Clone(derived), func(name string) bool { return slices.Contains(ofDecisionsOrRows, name) })
	same("written while it was in flight", inFlight, before, append(slices.Clone(lists), inLists...))
	same("written while it was in flight", inFlight, after, append(slices.DeleteFunc(slices.Clone(advance), func(name string) bool { return slices.Contains(lists, name) }), ofDecisionsOrRows...))
}

// Rules 2 and 9 see a piece as written only if the write is recorded:
// every answer that changes a field a snapshot carries records its piece,
// which a snapshot in flight then owes one more for (owesSnapshot). Each
// command here is answered with every list a snapshot also carries, so a
// command that comes to replace another of them unrecorded fails too. The
// one exception is a read of a saved view, which changes the results and
// records nothing: a snapshot never replaces a view's rows (results.go
// rule 2), so recording it would only cost a snapshot. The client's own
// read of the chosen view, alone and answered not saved, ends the choice
// and writes the notice, which it records as an operator's answer does
// (ownRemoval); it records no list, so it owes no confirmation.
// keptPiece is the piece of each field a piece is.
var keptPiece = map[string]piece{"results": pieceResults, "resultsTruncated": pieceResults, "memory": pieceMemory, "skills": pieceSkills, "projects": pieceProjects, "views": pieceViews, "questions": pieceQuestions, "routines": pieceRoutines, "board": pieceBoard, "decisionPage": pieceDecisionPage, "taskGroup": pieceTaskGroup, "notice": pieceNotice}

func TestEveryAnswerThatChangesAKeptFieldRecordsIt(t *testing.T) {
	t.Parallel()
	const ownRemoval = "open-view/OwnNotSaved"
	piece := keptPiece
	writes := map[string]string{"list-projects": "projects", "list-skills": "skills", "list-skill-sources": "skills", "edit-skill": "skills", "list-memory-sources": "memory", "list-results": "results", "list-views": "views", "list-provider-questions": "questions", "settle-provider-question": "questions", "routine-list": "routines", "routine-inspect": "routines", "board": "board"}
	unrecorded := map[string]string{"open-view": "results", ownRemoval: "results"}
	commands := []string{ownRemoval, "open-view", "inspect-task", "inspect-view", "evaluate-view", "query-view", "inspect-result", "list-connections", "inspect-connection", "list-connection-grants", "pause-connection"}
	for command := range writes {
		commands = append(commands, command)
	}
	slices.Sort(commands)
	question := store.ProviderQuestion{QuestionID: "pq_later", ConnectionID: "cn_a"}
	routine := store.RoutineView{Routine: store.Routine{RoutineID: "rt_later"}}
	value := protocol.Response{
		Memories:          []store.Memory{{Name: "later", Scope: "global"}},
		Views:             []store.View{{Name: "notes", KindFilter: "note"}},
		View:              &store.View{Name: "notes", KindFilter: "note"},
		Results:           []store.Result{waitNote},
		SkillSources:      []store.SkillSource{{Name: "later", Root: "/later"}},
		Projects:          []store.Project{{Name: "later", Root: "/later"}},
		Board:             &store.Board{Waiting: []store.WorkTask{waitTask}},
		ProviderQuestions: []store.ProviderQuestion{question},
		ProviderQuestion:  &question,
		RoutineViews:      []store.RoutineView{routine},
		RoutineView:       &routine,
	}
	field := func(m model, name string) string {
		var b strings.Builder
		printValue(&b, reflect.ValueOf(m).FieldByName(name), map[uintptr]bool{})
		return b.String()
	}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.results = []store.Result{waitSummary}
			before := readsClientOn(t, h, "cn_a")
			// A list asked for is in flight, so every write is kept for it.
			before.reads.inFlight, before.reads.inFlightKind, before.reads.inFlightOrigin, before.reads.inFlightAsked = true, readList, readAsked, before.written.count
			own := command == ownRemoval
			sent := map[bool]string{true: "open-view", false: command}[own]
			msg := response{command: sent, connectionID: "cn_a", value: value, mutation: mutationCommand(sent)}
			if resultsRequest(sent) {
				before, msg = chosen(before, msg)
			}
			if own {
				// The view shows, and the client's own read of it is out,
				// alone, and answered not saved.
				before, _ = before.applyResponse(msg)
				before, _ = before.readResults(protocol.Request{Command: "open-view", Name: msg.name})
				msg = answering(before, msg)
				msg.own, msg.err, msg.value = true, &protocol.Rejection{Message: notSaved}, protocol.Response{}
			}
			var after model
			if !own {
				after, _ = before.applyResponse(msg)
			} else {
				after, _ = before.handleResponse(msg)
				if after.choice.name != "" || after.written.owesSnapshot(before.written.count) {
					t.Fatalf("setup: chosen %q, owes a confirmation %t; want the choice ended owing none", after.choice.name, after.written.owesSnapshot(before.written.count))
				}
			}
			var recorded pieces
			for _, write := range after.written.between(before.written.count, after.written.count) {
				recorded |= 1 << write.piece
			}
			for name, p := range piece {
				if field(before, name) != field(after, name) && !recorded.has(p) && unrecorded[command] != name && piece[unrecorded[command]] != p {
					t.Errorf("%s changed %s without recording it", command, name)
				}
			}
			if name, ok := unrecorded[command]; ok && (field(before, name) == field(after, name) || recorded.has(piece[name])) {
				t.Errorf("%s changed %s %t and recorded it %t; want changed and unrecorded", command, name, field(before, name) != field(after, name), recorded.has(piece[name]))
			}
			if name, ok := writes[command]; ok && field(before, name) == field(after, name) {
				t.Errorf("setup: %s did not change %s", command, name)
			}
		})
	}
}
