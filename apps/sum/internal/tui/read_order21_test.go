package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 21's findings: the operator's selection in a
// list answered while a snapshot is in flight; a newer list kept through
// confirmations the host rejects; a snapshot sent before the operator chose
// a view; and the marker of a failed read kept while the same source is
// chosen again.

// selectable is one surface the operator selects a row on, whose list a
// snapshot carries: add puts row id into the host's store, open reads the
// surface, choose makes the operator's selection of row id, and selected is
// the selection shown.
type selectable struct {
	surface  string
	list     piece
	add      func(h *storeHost, id int64)
	open     func(d *driven) []response
	choose   func(m model, id int64) model
	selected func(m model) string
	want     func(id int64) string
}

// surfaceOpened opens surface.
func surfaceOpened(surface string) func(d *driven) []response {
	return func(d *driven) []response { return d.run(d.m.gotoSurface(surface)) }
}

// selectables are every surface whose list a snapshot carries and whose
// rows the operator selects.
func selectables(t *testing.T) []selectable {
	id := func(n int64) string { return fmt.Sprint(n) }
	return []selectable{
		{
			surface: "Results", list: pieceResults,
			add: func(h *storeHost, n int64) {
				h.results = append([]store.Result{{ID: n, Kind: "note", Content: fmt.Sprint("result ", n)}}, h.results...)
			},
			open:     surfaceOpened("Results"),
			choose:   func(m model, n int64) model { m.selectedResultID = n; return m },
			selected: func(m model) string { return fmt.Sprint(m.selectedResultID) },
			want:     id,
		},
		{
			// Task n is in Backlog; at width 100 the operator focuses that
			// group and selects it, and the group follows the task.
			surface: "Tasks", list: pieceBoard,
			add: func(h *storeHost, n int64) {
				group := map[bool]string{true: store.GroupWaiting, false: store.GroupBacklog}[n == 1]
				h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: n, Title: fmt.Sprint("task ", n), Lifecycle: "open", Group: group})
			},
			open: surfaceOpened("Tasks"),
			choose: func(m model, n int64) model {
				m.taskGroup, m.selectedTaskID = store.GroupBacklog, n
				return m
			},
			selected: func(m model) string { return fmt.Sprint(m.taskGroup, " ", m.selectedTaskID) },
			want:     func(n int64) string { return fmt.Sprint(store.GroupBacklog, " ", n) },
		},
		{
			surface: "Routines", list: pieceRoutines,
			add: func(h *storeHost, n int64) {
				h.routines = append(slices.Clone(h.routines), routineView(fmt.Sprint("rt_", n), "active"))
			},
			open:     surfaceOpened("Routines"),
			choose:   func(m model, n int64) model { m.selectedRoutineID = fmt.Sprint("rt_", n); return m },
			selected: func(m model) string { return m.selectedRoutineID },
			want:     func(n int64) string { return fmt.Sprint("rt_", n) },
		},
		{
			// Opening Connections reads the provider questions beside the
			// connection list.
			surface: "Questions", list: pieceQuestions,
			add: func(h *storeHost, n int64) {
				asked := question(fmt.Sprint("pq_", n), "pending")
				asked.UpdatedAt = n
				h.questions = append(slices.Clone(h.questions), asked)
			},
			open: func(d *driven) []response {
				sent := d.run(d.m.gotoSurface("Connections"))
				return []response{sentRequest(t, sent, "list-provider-questions")}
			},
			choose:   func(m model, n int64) model { m.selectedQuestionID = fmt.Sprint("pq_", n); return m },
			selected: func(m model) string { return m.selectedQuestionID },
			want:     func(n int64) string { return fmt.Sprint("pq_", n) },
		},
		{
			surface: "Views", list: pieceViews,
			add: func(h *storeHost, n int64) {
				h.views = append(slices.Clone(h.views), store.View{Name: fmt.Sprint("view ", n), KindFilter: "note", Revision: n})
			},
			open:     surfaceOpened("Views"),
			choose:   func(m model, n int64) model { m.selectedViewName = fmt.Sprint("view ", n); return m },
			selected: func(m model) string { return m.selectedViewName },
			want:     func(n int64) string { return fmt.Sprint("view ", n) },
		},
		{
			surface: "Memory", list: pieceMemory,
			add: func(h *storeHost, n int64) {
				h.memory = append(slices.Clone(h.memory), store.Memory{Name: fmt.Sprint("memory ", n), Scope: "space", Content: fmt.Sprint("memory ", n), Revision: n})
			},
			open: surfaceOpened("Memory"),
			choose: func(m model, n int64) model {
				m.selectedMemoryKey = memoryKey(store.Memory{Name: fmt.Sprint("memory ", n), Scope: "space"})
				return m
			},
			selected: func(m model) string { return strings.ReplaceAll(m.selectedMemoryKey, "\x00", "/") },
			want:     func(n int64) string { return fmt.Sprint("space/memory ", n, "/") },
		},
		{
			surface: "Skills", list: pieceSkills,
			add: func(h *storeHost, n int64) {
				h.skills = append(slices.Clone(h.skills), store.SkillSource{Name: fmt.Sprint("skill ", n), Scope: "space", Root: fmt.Sprint("/skills/", n), Revision: n})
			},
			open:     surfaceOpened("Skills"),
			choose:   func(m model, n int64) model { m.selectedSkillName = fmt.Sprint("skill ", n); return m },
			selected: func(m model) string { return m.selectedSkillName },
			want:     func(n int64) string { return fmt.Sprint("skill ", n) },
		},
		{
			surface: "Projects", list: pieceProjects,
			add: func(h *storeHost, n int64) {
				h.projects = append(slices.Clone(h.projects), store.Project{Name: fmt.Sprint("project ", n), Root: fmt.Sprint("/projects/", n), Revision: n})
			},
			open: func(d *driven) []response {
				typed, cmd := typeCommand(t, d.m, "/projects")
				return d.run(typed, cmd)
			},
			choose:   func(m model, n int64) model { m.activeProject = fmt.Sprint("/projects/", n); return m },
			selected: func(m model) string { return m.activeProject },
			want:     func(n int64) string { return fmt.Sprint("/projects/", n) },
		},
	}
}

// selectionHost is a host at 1 holding row 1 of every selectable list.
func selectionHost(t *testing.T) *storeHost {
	h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	for _, s := range selectables(t) {
		s.add(h, 1)
	}
	return h
}

// Review 21 finding P2 1 and its class, on every surface whose list a
// snapshot carries and whose rows the operator selects. Thread's snapshot
// waits behind the Connections list, is sent and read by the host at 1;
// row 2 is added at 2; the operator reads the surface, which shows rows 1
// and 2, and selects row 2; then the snapshot, which lacks row 2, is
// delivered, and five cursor polls answer everything. The selection is the
// operator's all the way through, and the client ends on the host's rows.
func TestASelectionInAListAnsweredWhileASnapshotIsInFlightStays(t *testing.T) {
	for _, s := range selectables(t) {
		t.Run(s.surface, func(t *testing.T) {
			h := selectionHost(t)
			d := drivenClient(t, h)
			snapshot := h.answer(heldThread(t, d, ""), "")
			h.sequence, h.next = 2, 2
			s.add(h, 2)
			d.answerAll(s.open(d))
			if got, want := shownList(d.m, s.list), shownList(shownBy(h.snapshot()), s.list); got != want {
				t.Fatalf("setup: the surface shows %s, want %s", got, want)
			}
			d.m = s.choose(d.m, 2).reconcileSelections()
			if got := s.selected(d.m); got != s.want(2) {
				t.Fatalf("setup: selected %s", got)
			}
			d.answerAll(d.deliver(snapshot))
			if got := s.selected(d.m); got != s.want(2) {
				t.Errorf("the older snapshot: selected %s, want %s", got, s.want(2))
			}
			d.cursorPolls(5)
			if got, want := shownList(d.m, s.list), shownList(shownBy(h.snapshot()), s.list); got != want || s.selected(d.m) != s.want(2) {
				t.Fatalf("after five polls: %s selected %s; want %s selected %s", got, s.selected(d.m), want, s.want(2))
			}
		})
	}
	// Connection rows are read through the one slot, so their list waits
	// for the snapshot in flight and shows after it; the selection made
	// then stays.
	t.Run("Connections", func(t *testing.T) {
		h := selectionHost(t)
		d := drivenClient(t, h)
		snapshot := h.answer(heldThread(t, d, ""), "")
		h.sequence, h.next = 2, 2
		h.rows = append(slices.Clone(h.rows), row("cn_b", "ae_1", "active", "ready"))
		sent := d.run(d.m.gotoSurface("Connections"))
		if slices.ContainsFunc(sent, func(req response) bool { return req.command == "list-connections" }) {
			t.Fatal("setup: the connection list was sent while the snapshot was in flight")
		}
		d.answerAll(sent)
		d.answerAll(d.deliver(snapshot))
		d.m.selectedConnectionID = "cn_b"
		d.cursorPolls(5)
		if d.m.selectedConnectionID != "cn_b" || len(d.m.connections) != 2 {
			t.Fatalf("after five polls: %d rows, selected %s; want cn_b of two", len(d.m.connections), d.m.selectedConnectionID)
		}
	})
}

// rejectingPolls delivers count cursor polls, answering everything each
// sends, with every snapshot rejected, and returns how many were sent.
func (d *driven) rejectingPolls(count int) int {
	snapshots := 0
	for range count {
		sent := d.deliver(d.h.poll(d.m))
		for len(sent) > 0 {
			answer := d.h.answer(sent[0], map[bool]string{true: d.m.choice.name}[sent[0].own])
			if sent[0].command == "snapshot" {
				snapshots++
				answer = failedList(answer, locked)
			}
			sent = append(sent[1:], d.deliver(answer)...)
		}
	}
	settled(d.t, d.m)
	return snapshots
}

// Review 21 finding P2 2, both of its reviewer's schedules: Thread's
// snapshot waits behind the Connections list, is sent and read by the host
// at At (with result At); the store is replaced at the same sequence with
// result Then, which the operator reads by opening Results; the older
// snapshot is delivered; five cursor polls take snapshots the host
// rejects. The newer list stays through the rejections, as on main, the
// client asks for the snapshot it owes once on each answered poll, never
// two at once, and when the host accepts one the client ends on the host's
// store.
func TestANewerListStaysThroughRejectedConfirmations(t *testing.T) {
	for _, c := range []struct{ at, then int64 }{{1, 2}, {10, 23}} {
		t.Run(fmt.Sprintf("At%d", c.at), func(t *testing.T) {
			h := &storeHost{rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			sameSequence{kind: "Results"}.store(h, 1, 1)
			d := drivenClient(t, h)
			held := heldThread(t, d, "")
			sameSequence{kind: "Results"}.store(h, c.at, c.at)
			snapshot := h.answer(held, "")
			h.replace(c.at, false)
			sameSequence{kind: "Results"}.store(h, c.at, c.then)
			d.answerAll(d.run(d.m.gotoSurface("Results")))
			d.answerAll(d.deliver(snapshot))
			want := fmt.Sprintf("[%d]", c.then)
			if ids(d.m.results) != want || d.m.selectedResultID != c.then {
				t.Fatalf("the older snapshot: results %s selected %d, want %s", ids(d.m.results), d.m.selectedResultID, want)
			}
			if snapshots := d.rejectingPolls(5); snapshots != 5 || ids(d.m.results) != want || !strings.Contains(d.m.notice, "database is locked") {
				t.Fatalf("five rejecting polls: %d snapshots, results %s notice %q; want 5, %s and the rejection", snapshots, ids(d.m.results), d.m.notice, want)
			}
			if snapshots := d.cursorPolls(1) + d.cursorPolls(4); snapshots != 1 || ids(d.m.results) != want || d.m.sequence != h.sequence {
				t.Fatalf("after the host accepts: %d snapshots, sequence %d results %s; want 1, %d %s", snapshots, d.m.sequence, ids(d.m.results), h.sequence, want)
			}
		})
	}
}

// Review 19 finding P2 1's order with every confirmation rejected and then
// accepted: Results is read at 10 from the old store while Thread's
// snapshot is in flight, the host reads the snapshot from a store replaced
// at 10 with result 23. The older list shows until a snapshot sent after
// it applies, as on a main that cannot take a snapshot either, and then
// the host's store shows.
func TestAnOlderListShowsUntilAConfirmationApplies(t *testing.T) {
	h := &storeHost{rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	sameSequence{kind: "Results"}.store(h, 1, 1)
	d := drivenClient(t, h)
	held := heldThread(t, d, "")
	sameSequence{kind: "Results"}.store(h, 10, 10)
	d.answerAll(d.run(d.m.gotoSurface("Results")))
	h.replace(10, false)
	sameSequence{kind: "Results"}.store(h, 10, 23)
	d.answerAll(d.deliver(h.answer(held, "")))
	if ids(d.m.results) != "[10]" || d.m.sequence != 10 {
		t.Fatalf("the snapshot: sequence %d results %s; want the list's [10] at 10", d.m.sequence, ids(d.m.results))
	}
	if snapshots := d.rejectingPolls(3); snapshots != 3 || ids(d.m.results) != "[10]" {
		t.Fatalf("three rejecting polls: %d snapshots, results %s; want 3, [10]", snapshots, ids(d.m.results))
	}
	if snapshots := d.cursorPolls(3); snapshots != 1 || ids(d.m.results) != "[23]" {
		t.Fatalf("three accepted polls: %d snapshots, results %s; want 1, [23]", snapshots, ids(d.m.results))
	}
}

// olderView is one schedule of review 21 finding P2 3 and its neighbors: at
// 3 the host holds summary 1 and note 2, and only the notes view. Thread's
// snapshot waits behind the Connections list and is read from that store.
// Then the summaries view is saved, in a store replaced at 3 (replace) or at
// the next sequence; the operator types /view-open summaries, whose answer
// is held; and the older snapshot is delivered before the answer
// (snapshotFirst, the reviewer's order) or after it.
//
// listHeld opens Results before the snapshot is sent and holds its list
// until both answers are delivered, so a read of results is outstanding
// when the snapshot is sent and when the operator chooses: the choice is
// stamped at what was sent, not at what was answered.
type olderView struct {
	replace, snapshotFirst, listHeld bool
}

func (s olderView) run(t *testing.T) {
	h := &storeHost{sequence: 3, next: 3, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, views: []store.View{{Name: "notes", KindFilter: "note", Revision: 1}}}
	h.results = []store.Result{{ID: 2, Kind: "note", Content: "result 2"}, {ID: 1, Kind: "summary", Content: "result 1"}}
	d := drivenClient(t, h)
	var list response
	if s.listHeld {
		list = sentRequest(t, d.run(d.m.gotoSurface("Results")), "list-results")
	}
	snapshot := h.answer(heldThread(t, d, ""), "")
	if s.replace {
		h.replace(3, false)
	} else {
		h.sequence, h.next = 4, 4
	}
	h.views = openable()
	typed, cmd := typeCommand(t, d.m, "/view-open summaries")
	open := h.answer(sentRequest(t, d.run(typed, cmd), "open-view"), "summaries")
	answers := []response{open, snapshot}
	if s.snapshotFirst {
		answers = []response{snapshot, open}
	}
	for _, answer := range answers {
		d.answerAll(d.deliver(answer))
		if d.m.choice.name != "summaries" || strings.Contains(d.m.notice, "no longer saved") {
			t.Fatalf("the %s: chosen %q notice %q; want summaries chosen, no notice", answer.command, d.m.choice.name, d.m.notice)
		}
	}
	if s.listHeld {
		d.answerAll(d.deliver(h.answer(list, "")))
	}
	if ids(d.m.results) != "[1]" {
		t.Fatalf("both answers: results %s, want the view's [1]", ids(d.m.results))
	}
	d.cursorPolls(5)
	if d.m.choice.name != "summaries" || ids(d.m.results) != "[1]" || strings.Contains(d.m.notice, "no longer saved") {
		t.Fatalf("after five polls: chosen %q results %s notice %q; want summaries [1]", d.m.choice.name, ids(d.m.results), d.m.notice)
	}
}

// Review 21 finding P2 3, its reviewer's order and neighbors: a snapshot
// sent before the operator chose the view never ends the choice nor says
// the view is gone, whether it is delivered before the view's answer or
// after it, from a store replaced at the same sequence or before an
// ordinary advance, and with a Results list outstanding across both.
func TestASnapshotSentBeforeAViewWasChosenNeverEndsIt(t *testing.T) {
	for _, s := range []olderView{{true, true, false}, {true, false, false}, {false, true, false}, {false, false, false}, {true, true, true}, {false, false, true}} {
		name := map[bool]string{true: "ReplacedAt3", false: "AdvancedTo4"}[s.replace] + map[bool]string{true: "/SnapshotFirst", false: "/OpenFirst"}[s.snapshotFirst] + map[bool]string{true: "/ListHeld"}[s.listHeld]
		t.Run(name, s.run)
	}
}

// The neighbor of finding P2 3 that must still end the choice: the view is
// removed after the operator chose it, and the snapshot the next poll takes
// lacks it. The client's own read of the view, sent alone, is not found,
// which ends the choice: the newest results show and the notice says the
// view is no longer saved. When the view's answer, read before the removal,
// is held until after that snapshot, the snapshot leaves the choice, the
// answer shows its rows, and the own read sent alone after it ends the
// choice the same way.
func TestASnapshotSentAfterAViewWasChosenAndRemovedEndsIt(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "Answered", true: "AnswerHeld"}[held], func(t *testing.T) {
			h := viewHost(3)
			d := drivenClient(t, h)
			typed, cmd := typeCommand(t, d.m, "/view-open summaries")
			open := sentRequest(t, d.run(typed, cmd), "open-view")
			answer := h.answer(open, "summaries")
			if !held {
				d.answerAll(d.deliver(answer))
			}
			h.sequence, h.next = 4, 4
			h.views = slices.DeleteFunc(openable(), func(view store.View) bool { return view.Name == "summaries" })
			d.answerAll(d.deliver(h.poll(d.m)))
			ended := func(when string) {
				t.Helper()
				if d.m.choice.name != "" || ids(d.m.results) != ids(h.results) || !strings.Contains(d.m.notice, "View summaries is no longer saved") {
					t.Fatalf("%s: chosen %q results %s notice %q; want the newest results and the notice", when, d.m.choice.name, ids(d.m.results), d.m.notice)
				}
			}
			if !held {
				ended("the newer snapshot and the read alone")
				return
			}
			if d.m.choice.name != "summaries" || strings.Contains(d.m.notice, "no longer saved") {
				t.Fatalf("the newer snapshot with the open outstanding: chosen %q notice %q; want summaries kept", d.m.choice.name, d.m.notice)
			}
			d.answerAll(d.deliver(answer))
			ended("the held answer and the read alone")
		})
	}
}

// Review 21 finding P2 5 and its neighbors: the marker of a failed read of
// the chosen source stays while the operator chooses that source again and
// its read waits, through a second failure, until rows of it show; choosing
// another source clears it. For the newest results, a Results list fails
// over a view's rows and the operator opens Results again.
func TestTheMarkerStaysWhileTheSameSourceIsChosenAgain(t *testing.T) {
	t.Parallel()
	marked := func(d *driven) bool { return (&viewRun{driven: d}).marked() }
	t.Run("View", func(t *testing.T) {
		d := drivenClient(t, viewHost(3))
		typed, cmd := typeCommand(t, d.m, "/view-open summaries")
		d.deliver(failedList(d.h.answer(sentRequest(t, d.run(typed, cmd), "open-view"), "summaries"), locked))
		if !marked(d) {
			t.Fatal("setup: the rejected view is not marked")
		}
		typed, cmd = typeCommand(t, d.m, "/view-open summaries")
		again := sentRequest(t, d.run(typed, cmd), "open-view")
		if !marked(d) {
			t.Fatal("choosing the same view again while its read waits cleared the marker")
		}
		d.deliver(failedList(d.h.answer(again, "summaries"), locked))
		if !marked(d) {
			t.Fatal("the second rejection: not marked")
		}
		typed, cmd = typeCommand(t, d.m, "/view-open summaries")
		third := sentRequest(t, d.run(typed, cmd), "open-view")
		d.deliver(d.h.answer(third, "summaries"))
		if marked(d) || ids(d.m.results) != "[1]" {
			t.Fatalf("the successful read: marked %t results %s; want [1] unmarked", marked(d), ids(d.m.results))
		}
	})
	t.Run("AnotherView", func(t *testing.T) {
		d := drivenClient(t, viewHost(3))
		typed, cmd := typeCommand(t, d.m, "/view-open summaries")
		d.deliver(failedList(d.h.answer(sentRequest(t, d.run(typed, cmd), "open-view"), "summaries"), locked))
		typed, cmd = typeCommand(t, d.m, "/view-open notes")
		d.run(typed, cmd)
		if marked(d) {
			t.Fatal("choosing another view kept the marker")
		}
	})
	t.Run("Results", func(t *testing.T) {
		r := &viewRun{driven: drivenClient(t, viewHost(3))}
		r.open("summaries")
		r.deliver(failedList(r.h.answer(sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results"), ""), locked))
		if !r.marked() {
			t.Fatal("setup: the rejected list over the view's rows is not marked")
		}
		for range 2 {
			again := sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results")
			if !r.marked() {
				t.Fatal("opening Results again while its list waits cleared the marker")
			}
			r.answerAll(r.deliver(failedList(r.h.answer(again, ""), locked)))
			if !r.marked() {
				t.Fatal("the next rejection: not marked")
			}
		}
		r.answerAll(r.run(r.m.gotoSurface("Results")))
		if r.marked() || ids(r.m.results) != "[1 2 3]" {
			t.Fatalf("the successful list: marked %t results %s", r.marked(), ids(r.m.results))
		}
	})
}

// Review 21 finding P3 2: at width 100 with Waiting task 1 and Backlog
// task 2, Thread's snapshot waits behind the Connections list, is sent and
// read; a poll is lost and an empty poll asks for the recovery snapshot,
// which waits; the board is read and the operator focuses Backlog; another
// lost poll drops the recovery snapshot unsent; the discarded snapshot is
// delivered. The board is replaced at the same sequence with only task 1,
// and the next cursor poll sends the owed recovery snapshot. It keeps the
// group the operator focused after the recovery was first asked for, as
// main's recovery snapshot, sent then, would have.
func TestARecoveryOwedAcrossASnapshotThatOwesKeepsItsFirstAsk(t *testing.T) {
	h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	h.tasks = []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}, {ID: 2, Title: "task 2", Lifecycle: "open", Group: store.GroupBacklog}}
	d := drivenClient(t, h)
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
	h.replace(1, false)
	h.tasks = h.tasks[:1]
	d.cursorPolls(1)
	if d.m.taskGroup != store.GroupBacklog || sortedTasks(d.m.board)[0] != "1:waiting" || len(d.m.board.Backlog) != 0 {
		t.Fatalf("after the recovery: group %s tasks %v; want Backlog focused over task 1 alone", d.m.taskGroup, sortedTasks(d.m.board))
	}
}
