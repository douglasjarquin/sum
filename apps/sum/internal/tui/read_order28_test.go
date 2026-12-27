package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 28's findings, five places where the
// documentation used one word for two things the code tells apart: the
// client sending a read and the host serving it; a typed read dropped
// before it was sent and one discarded in flight; the newest results the
// client received and those it kept; a list's rows and the rows a project
// filter shows of it; and an answer delivered and one that wrote what a
// snapshot carries. The last test is the dedicated Tasks case review 27's
// check of README's selection rule ran.

// Review 28 finding P2 1 (the reviewer's TestReview28Send): the schedule of
// TestAsksForASnapshotWhileItWaitsAreSentAsOne, with the store advanced
// again after the list's answer sent the one snapshot both asks share and
// before the host serves it. The request carries no store position, so the
// host reads the store as it is when it serves the request, here at 3, not
// as it was when the client sent it, at 2. The client's send still bounds
// what the answer keeps of the client's own writes: a group focused after
// the latest ask stays, one focused before it follows task 2 to Waiting.
func TestTheHostReadsAMergedSnapshotWhenItServesIt(t *testing.T) {
	t.Parallel()
	for _, after := range []bool{false, true} {
		t.Run(map[bool]string{false: "Between", true: "After"}[after], func(t *testing.T) {
			h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			h.tasks = []store.WorkTask{
				{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting},
				{ID: 2, Title: "task 2", Lifecycle: "open", Group: store.GroupBacklog},
			}
			d := drivenClient(t, h)
			d.m.taskGroup, d.m.selectedTaskID = store.GroupWaiting, 1
			sent := d.run(d.m.gotoSurface("Connections"))
			d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
			list := sentRequest(t, sent, "list-connections")
			for ask := range 2 {
				d.m.surface = "Tasks"
				if sent := d.run(d.m.gotoSurface("Thread")); len(sent) != 0 {
					t.Fatalf("ask %d sent %d requests while the list was in flight", ask+1, len(sent))
				}
				if ask == 0 && !after || ask == 1 && after {
					d.m.surface = "Tasks"
					if d.answerAll(d.deliver(letter("l"))); d.m.taskGroup != store.GroupBacklog || d.m.selectedTaskID != 2 {
						t.Fatalf("setup: l focused %q selecting %d", d.m.taskGroup, d.m.selectedTaskID)
					}
				}
			}
			h.sequence, h.next = 2, 2
			h.tasks[1].Group = store.GroupWaiting
			released := d.deliver(h.answer(list, ""))
			if snapshots := slices.DeleteFunc(slices.Clone(released), func(req response) bool { return req.command != "snapshot" }); len(snapshots) != 1 {
				t.Fatalf("the list's answer sent %d snapshots, want the one both asks share", len(snapshots))
			}
			// Sent at 2; the store moves on before the host serves it.
			h.sequence, h.next = 3, 3
			h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: 3, Title: "task 3", Lifecycle: "open", Group: store.GroupBacklog})
			if d.answerAll(released); d.m.sequence != 3 || findTask(d.m.board, 3) == nil {
				t.Fatalf("the snapshot shows sequence %d, task 3 shown %t; want the store when the host served it, 3", d.m.sequence, findTask(d.m.board, 3) != nil)
			}
			want := map[bool]string{false: store.GroupWaiting, true: store.GroupBacklog}[after]
			if d.m.taskGroup != want || d.m.selectedTaskID != 2 {
				t.Fatalf("focused %q selecting %d, want %q selecting 2", d.m.taskGroup, d.m.selectedTaskID, want)
			}
		})
	}
}

// Review 28 finding P2 2 (the reviewer's TestReview28Drop): the Connections
// list is held, /connections typed behind it, and a lost poll drops it
// unsent, so the row names it from loss 1. The old list is answered, and
// /connections typed again is sent and held, and Tasks opened, its board
// held. A second poll is lost.
//
// InFlight: the typed read in flight is discarded, which ends read pending
// but does not move the loss the row dates from, since nothing typed was
// waiting to be sent; the board, sent before loss 2, then ends the row.
// Unsent: /connection-grants cn_a is typed and waits behind /connections,
// so loss 2 drops a typed read unsent and the row dates from loss 2; the
// board's answer leaves it, and only an answer to a request the operator
// sent after loss 2 ends it.
func TestOnlyALossThatDropsATypedReadBeforeSendingItMovesTheDroppedReadsRow(t *testing.T) {
	t.Parallel()
	for _, unsent := range []bool{false, true} {
		t.Run(map[bool]string{false: "InFlight", true: "Unsent"}[unsent], func(t *testing.T) {
			h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			d := drivenClient(t, h)
			sent := d.run(d.m.gotoSurface("Connections"))
			d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
			list := sentRequest(t, sent, "list-connections")
			if typed, cmd := typeCommand(t, d.m, "/connections"); len(d.run(typed, cmd)) != 0 || !d.m.reads.typedPending() {
				t.Fatalf("setup: /connections is not waiting (reads %+v)", d.m.reads)
			}
			d.answerAll(d.deliver(refused))
			shown := func(step string, want bool) {
				t.Helper()
				if got := len(d.m.reads.dropped) > 0 && strings.Contains(d.m.View().Content, "dropped: the host was lost"); got != want {
					t.Fatalf("%s: dropped row shown %t, want %t (dropped %v, losses %d, from loss %d)", step, got, want, d.m.reads.dropped, d.m.reads.losses, d.m.reads.droppedAt)
				}
			}
			shown("after loss 1", true)
			d.answerAll(d.deliver(h.answer(list, "")))
			shown("after the list sent before loss 1", true)
			typed, cmd := typeCommand(t, d.m, "/connections")
			again := sentRequest(t, d.run(typed, cmd), "list-connections")
			board := sentRequest(t, d.run(d.m.gotoSurface("Tasks")), "board")
			if unsent {
				typed, cmd := typeCommand(t, d.m, "/connection-grants cn_a")
				if len(d.run(typed, cmd)) != 0 || !d.m.reads.asked(readGrants) {
					t.Fatalf("setup: /connection-grants is not waiting (reads %+v)", d.m.reads)
				}
			}
			d.answerAll(d.deliver(refused))
			if d.m.reads.losses != 2 || d.m.reads.typedPending() {
				t.Fatalf("setup: losses %d, read pending %t; want 2 losses and nothing pending", d.m.reads.losses, d.m.reads.typedPending())
			}
			wantFrom := map[bool]uint64{false: 1, true: 2}[unsent]
			if d.m.reads.droppedAt != wantFrom {
				t.Fatalf("after loss 2: the row dates from loss %d, want %d", d.m.reads.droppedAt, wantFrom)
			}
			shown("after loss 2", true)
			d.answerAll(d.deliver(h.answer(board, "")))
			shown("after the board sent before loss 2", unsent)
			// The discarded /connections changes nothing when it arrives.
			d.answerAll(d.deliver(h.answer(again, "")))
			shown("after the discarded /connections", unsent)
			if unsent {
				typed, cmd := typeCommand(t, d.m, "/connections")
				d.answerAll(d.run(typed, cmd))
				shown("after /connections typed after loss 2", false)
			}
		})
	}
}

// Review 28 finding P2 3 (the reviewer's TestReview28Aside): summary 1 and
// note 2 at 2; Thread's snapshot is sent and held. Listed: a Results list
// [1 2] is answered and applies while the snapshot is out. Note 3 is added,
// the summaries view opened, and the view removed at 4; the snapshot, read
// now, carries the newest results [1 2 3], and the client's own read of the
// view, alone, finds it not saved and ends the choice. The rows shown are
// the newest results the client kept: with Listed the snapshot left the
// list written after its send, so its results never became the newest kept
// and the rows are [1 2], under the notice that says the newest show;
// without it they are the snapshot's [1 2 3]. The snapshot that left the
// list owes a confirmation, which three quiet polls take, ending on the
// host's [1 2 3].
func TestAViewThatEndsShowsTheNewestResultsTheClientKept(t *testing.T) {
	t.Parallel()
	for _, listed := range []bool{true, false} {
		t.Run(map[bool]string{true: "Listed", false: "Received"}[listed], func(t *testing.T) {
			h := viewHost(2)
			r := &viewRun{driven: drivenClient(t, h)}
			snapshot := heldThread(t, r.driven, "")
			if listed {
				r.answerAll(r.run(r.m.gotoSurface("Results")))
				if ids(r.m.choice.newest) != "[1 2]" {
					t.Fatalf("setup: the list kept %s as the newest", ids(r.m.choice.newest))
				}
			}
			add(h, "note")
			r.open("summaries")
			h.views = withoutSummaries()
			h.sequence++
			h.next = h.sequence
			r.answerAll(r.deliver(h.answer(snapshot, "")))
			want := map[bool]string{true: "[1 2]", false: "[1 2 3]"}[listed]
			if r.m.choice.name != "" || ids(r.m.results) != want || !strings.Contains(r.m.notice, viewGone("summaries")) {
				t.Fatalf("after the view's own read: chosen %q, results %s, notice %q; want the newest kept, %s, with the ending notice", r.m.choice.name, ids(r.m.results), r.m.notice, want)
			}
			if r.m.reads.confirm != listed {
				t.Fatalf("confirmation owed %t, want %t", r.m.reads.confirm, listed)
			}
			snapshots := r.cursorPolls(3)
			if wantSnapshots := map[bool]int{true: 1, false: 0}[listed]; snapshots != wantSnapshots || ids(r.m.results) != "[1 2 3]" || r.m.reads.confirm {
				t.Fatalf("after three quiet polls: %d snapshots, results %s, confirmation owed %t; want %d and the host's [1 2 3]", snapshots, ids(r.m.results), r.m.reads.confirm, wantSnapshots)
			}
		})
	}
}

// Review 28 finding P2 4 (the reviewer's TestReview28Space): the Moved
// schedule of TestASelectionInAListASnapshotLeavesStaysOnlyWhileShownUnderTheActiveProject
// with a space-scoped row, shared, beside project p's first and second at
// /a; the shared skill is rooted at /a too. Thread's snapshot is sent and
// held, the surface's list answered after the send, and second selected.
// Moved: p moves to /b, so the active project becomes /b, the project-scoped
// rows are hidden, and the shared row, eligible for every project, is
// selected. Cleared: the store holds no project, so no project is active,
// the surface shows every row it has, and second stays selected. The list
// the answer wrote stays in both.
func TestAProjectFilterHidesOnlyProjectScopedRows(t *testing.T) {
	t.Parallel()
	shared := map[string]func(h *storeHost){
		"Memory": func(h *storeHost) {
			h.memory = append(slices.Clone(h.memory), store.Memory{Name: "shared", Scope: "space", Content: "shared", Revision: 1})
		},
		"Skills": func(h *storeHost) {
			h.skills = append(slices.Clone(h.skills), store.SkillSource{Name: "shared", Scope: "space", Root: "/a", Revision: 1})
		},
	}
	sharedKey := map[string]string{"Memory": "space/shared/", "Skills": "shared"}
	for _, s := range projectScopedLists() {
		for _, cleared := range []bool{false, true} {
			t.Run(s.surface+map[bool]string{false: "/Moved", true: "/Cleared"}[cleared], func(t *testing.T) {
				h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, projects: []store.Project{{Name: "p", Root: "/a", Revision: 1}}}
				s.add(h, "first", "/a")
				s.add(h, "second", "/a")
				shared[s.surface](h)
				d := drivenClient(t, h)
				snapshot := heldThread(t, d, "")
				d.answerAll(d.run(d.m.gotoSurface(s.surface)))
				d.m = s.choose(d.m, "second", "/a").reconcileSelections()
				if got := s.selected(d.m); got != s.want("second", "/a") {
					t.Fatalf("setup: selected %s", got)
				}
				h.sequence, h.next = 2, 2
				h.projects = []store.Project{{Name: "p", Root: "/b", Revision: 2}}
				if cleared {
					h.projects = []store.Project{}
				}
				d.answerAll(d.deliver(h.answer(snapshot, "")))
				if shown := shownList(d.m, map[string]piece{"Memory": pieceMemory, "Skills": pieceSkills}[s.surface]); !strings.Contains(shown, "second") || !strings.Contains(shown, "shared") {
					t.Fatalf("the snapshot replaced the %s list the answer wrote after it was sent: %s", s.surface, shown)
				}
				content := d.m.View().Content
				wantActive, wantSelected := "/b", sharedKey[s.surface]
				if cleared {
					wantActive, wantSelected = "", s.want("second", "/a")
				}
				if d.m.activeProject != wantActive || s.selected(d.m) != wantSelected || strings.Contains(content, s.empty) || !strings.Contains(content, "shared") {
					t.Fatalf("active project %q, selected %q, empty notice %t, shared shown %t; want %q selecting %q with shared shown", d.m.activeProject, s.selected(d.m), strings.Contains(content, s.empty), strings.Contains(content, "shared"), wantActive, wantSelected)
				}
				if cleared && (!strings.Contains(content, "first") || !strings.Contains(content, "second")) {
					t.Fatalf("with no active project the surface hides a row it has:\n%s", content)
				}
				d.cursorPolls(5)
				if d.m.reads.confirm || d.m.sequence != h.sequence {
					t.Fatalf("after five polls: confirmation owed %t at %d, want none at %d", d.m.reads.confirm, d.m.sequence, h.sequence)
				}
			})
		}
	}
}

// Review 28 finding P2 5 (the reviewer's TestReview28Ignored): summary 1
// and note 2 at 2; Thread's snapshot is sent and held, and a Results list
// sent and held. Ignored: the summaries view is opened, then the list
// arrives while it is chosen, so it writes nothing, and the snapshot, read
// now, owes no confirmation: the view stays chosen and three quiet polls
// take no snapshot. Applied: the list arrives first, while the newest
// results are chosen, and writes them, so the snapshot owes a confirmation,
// which the next answered poll takes.
func TestOnlyAnAnswerThatWroteWhatASnapshotCarriesOwesAConfirmation(t *testing.T) {
	t.Parallel()
	for _, ignored := range []bool{true, false} {
		t.Run(map[bool]string{true: "Ignored", false: "Applied"}[ignored], func(t *testing.T) {
			h := viewHost(2)
			r := &viewRun{driven: drivenClient(t, h)}
			snapshot := heldThread(t, r.driven, "")
			list := h.answer(sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results"), "")
			if !ignored {
				r.answerAll(r.deliver(list))
			}
			r.open("summaries")
			listed := r.m.choice.listed
			if ignored {
				r.answerAll(r.deliver(list))
				if r.m.choice.listed != listed || ids(r.m.results) != "[1]" {
					t.Fatalf("setup: the list under the chosen view applied: listed %d, results %s", r.m.choice.listed, ids(r.m.results))
				}
			}
			r.answerAll(r.deliver(h.answer(snapshot, "")))
			if r.m.choice.name != "summaries" || r.m.reads.confirm != !ignored {
				t.Fatalf("after the snapshot: chosen %q, confirmation owed %t; want summaries, owed %t", r.m.choice.name, r.m.reads.confirm, !ignored)
			}
			if snapshots, want := r.cursorPolls(3), map[bool]int{true: 0, false: 1}[ignored]; snapshots != want || r.m.reads.confirm || r.m.choice.name != "summaries" {
				t.Fatalf("after three quiet polls: %d snapshots, confirmation owed %t, chosen %q; want %d, none owed, summaries", snapshots, r.m.reads.confirm, r.m.choice.name, want)
			}
		})
	}
}

// Review 28's check of README's selection rule for Tasks (the reviewer's
// TestReview28Board): at width 140, Waiting holds task 1 and Backlog task 2;
// Thread's snapshot is sent and held. Kept: Tasks is opened, its board,
// holding task 2, answered after the send, and the operator selects task 2
// with Waiting focused. Task 2 is closed out of the store at 2 and the
// snapshot, read then, lacks it, but leaves the board the answer wrote, so
// task 2, still on the board in an unfocused group, stays selected and
// Waiting stays focused. Replaced: the board is answered before the
// snapshot is sent, so the snapshot replaces it and the selection moves to
// a task shown. Narrow: Kept at width 100, where the focused group follows
// the selection to Backlog.
func TestASelectedTaskAnywhereOnAKeptBoardStaysSelected(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		width int
		kept  bool
	}{{"Kept", 140, true}, {"Replaced", 140, false}, {"Narrow", 100, true}} {
		t.Run(c.name, func(t *testing.T) {
			h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
			h.tasks = []store.WorkTask{
				{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting},
				{ID: 2, Title: "task 2", Lifecycle: "open", Group: store.GroupBacklog},
			}
			d := drivenClient(t, h)
			d.m.width = c.width
			first := map[bool]string{true: "", false: "Tasks"}[c.kept]
			snapshot := heldThread(t, d, first)
			if c.kept {
				d.answerAll(d.run(d.m.gotoSurface("Tasks")))
			}
			d.m.surface, d.m.taskGroup, d.m.selectedTaskID = "Tasks", store.GroupWaiting, 2
			if d.m = d.m.reconcileSelections(); d.m.selectedTaskID != 2 {
				t.Fatalf("setup: selected %d", d.m.selectedTaskID)
			}
			h.sequence, h.next = 2, 2
			h.tasks = h.tasks[:1]
			d.answerAll(d.deliver(h.answer(snapshot, "")))
			wantSelected, wantGroup := int64(2), store.GroupWaiting
			switch {
			case !c.kept:
				wantSelected = 1
			case c.width < 120:
				wantGroup = store.GroupBacklog
			}
			if onBoard := findTask(d.m.board, 2) != nil; onBoard != c.kept || d.m.selectedTaskID != wantSelected || d.m.taskGroup != wantGroup {
				t.Fatalf("task 2 on the board %t, selected %d, focused %q; want on the board %t, selected %d, focused %q", onBoard, d.m.selectedTaskID, d.m.taskGroup, c.kept, wantSelected, wantGroup)
			}
			if c.kept && !d.m.reads.confirm {
				t.Fatal("the snapshot that left the board owes no confirmation")
			}
			d.cursorPolls(3)
			if findTask(d.m.board, 2) != nil || d.m.selectedTaskID != 1 || d.m.reads.confirm {
				t.Fatalf("after three polls: task 2 on the board %t, selected %d, confirmation owed %t; want the host's board selecting 1", findTask(d.m.board, 2) != nil, d.m.selectedTaskID, d.m.reads.confirm)
			}
		})
	}
}
