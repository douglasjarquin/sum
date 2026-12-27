package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow review 27's findings, three statements the shortened
// documentation made without a condition the code applies: a late Results
// list replaces what a snapshot showed only while the newest results are
// chosen and no later list has applied, where a later list that was only
// answered, rejected, does not count; a selection in a list a snapshot
// leaves stays only while its row is shown under the active project the
// snapshot leaves, so Memory and Skills can lose it to a project change;
// and asks for a read made while it waits are sent as one request, whose
// window starts at the latest ask.

// lateList is review 27 P2 1's schedule (the reviewer's
// TestShared27LateResults) with its neighbors: summary 1 and note 2 at 2;
// Results is opened and its list A read and held; note 3 is added at 3;
// later is what happens next: Applied opens Results again and answers its
// list B, Omitted sends no list B, Rejected opens Results again and B is
// refused as locked, and ViewChosen opens the summaries view instead. Then
// the update poll's snapshot, showing [1 2 3], applies, and A is
// delivered.
func lateList(t *testing.T, later string) {
	h := viewHost(2)
	d := drivenClient(t, h)
	a := h.answer(sentRequest(t, d.run(d.m.gotoSurface("Results")), "list-results"), "")
	add(h, "note")
	switch later {
	case "Applied", "Rejected":
		d.answerAll(d.run(d.m.gotoSurface("Tasks")))
		b := h.answer(sentRequest(t, d.run(d.m.gotoSurface("Results")), "list-results"), "")
		if later == "Rejected" {
			b = failedList(b, locked)
		}
		d.answerAll(d.deliver(b))
	case "ViewChosen":
		r := &viewRun{driven: d}
		r.open("summaries")
	}
	if snapshots := d.answerAll(d.deliver(h.poll(d.m))); snapshots != 1 || ids(d.m.choice.newest) != "[1 2 3]" {
		t.Fatalf("setup: the update poll took %d snapshots, newest %s", snapshots, ids(d.m.choice.newest))
	}
	listed := d.m.choice.listed
	d.answerAll(d.deliver(a))
	want := map[string]string{"Applied": "[1 2 3]", "Omitted": "[1 2]", "Rejected": "[1 2]", "ViewChosen": "[1]"}[later]
	if got := ids(d.m.results); got != want {
		t.Fatalf("the late list A over a later list %s: results %s, want %s", later, got, want)
	}
	if applied := d.m.choice.listed != listed; applied != (later == "Omitted" || later == "Rejected") {
		t.Fatalf("the late list A over a later list %s: listed %d, was %d", later, d.m.choice.listed, listed)
	}
	// What a late list shows can stay: the store reports no update, so
	// quiet polls take no snapshot, until Ctrl+R takes one.
	d.cursorPolls(5)
	if got := ids(d.m.results); got != want {
		t.Fatalf("after five quiet polls: results %s, want %s", got, want)
	}
	if later == "ViewChosen" {
		return
	}
	d.answerAll(d.refresh())
	if got := ids(d.m.results); got != "[1 2 3]" {
		t.Fatalf("after Ctrl+R: results %s, want [1 2 3]", got)
	}
}

// Review 27 finding P2 1: a slow Results list, read before a newer snapshot
// and delivered after it, replaces what the snapshot showed only while the
// newest results are chosen and no list sent after it has already applied.
// A later list that was answered but refused does not bound it, nor does
// one never sent; a later list that applied does, and so does a saved view
// chosen meanwhile. Main shows [1 2] in the first three cases.
func TestALateResultsListReplacesASnapshotUnlessALaterListApplied(t *testing.T) {
	t.Parallel()
	for _, later := range []string{"Applied", "Omitted", "Rejected", "ViewChosen"} {
		t.Run(later, func(t *testing.T) { lateList(t, later) })
	}
}

// Review 27 finding P2 1's ordering (the reviewer's TestReview27Ordering):
// summary 1 and note 2 at 2 with the summaries view chosen; Results is
// opened twice, lists A and B read and held. B answered first decides
// whether A still applies: refused, it marks the view's rows and leaves the
// applied bound where it was, so A then shows [1 2] unmarked and sets the
// bound; successful, it applies and bounds A, which changes nothing.
func TestOnlyAnAppliedListBoundsAnEarlierOne(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{true, false} {
		t.Run(map[bool]string{true: "LaterRefused", false: "LaterApplied"}[refused], func(t *testing.T) {
			h := viewHost(2)
			r := &viewRun{driven: drivenClient(t, h)}
			r.open("summaries")
			a := h.answer(sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results"), "")
			r.answerAll(r.run(r.m.gotoSurface("Tasks")))
			b := h.answer(sentRequest(t, r.run(r.m.gotoSurface("Results")), "list-results"), "")
			if b.resultsRead <= a.resultsRead {
				t.Fatalf("setup: list B read %d, A %d", b.resultsRead, a.resultsRead)
			}
			if refused {
				b = failedList(b, locked)
			}
			r.answerAll(r.deliver(b))
			wantRows, wantMarked, wantListed := "[1 2]", false, b.resultsRead
			if refused {
				wantRows, wantMarked, wantListed = "[1]", true, 0
			}
			if ids(r.m.results) != wantRows || r.marked() != wantMarked || r.m.choice.listed != wantListed {
				t.Fatalf("after B: results %s marked %t listed %d; want %s marked %t listed %d", ids(r.m.results), r.marked(), r.m.choice.listed, wantRows, wantMarked, wantListed)
			}
			r.answerAll(r.deliver(a))
			if refused {
				wantListed = a.resultsRead
			}
			if ids(r.m.results) != "[1 2]" || r.marked() || r.m.choice.listed != wantListed {
				t.Fatalf("after A: results %s marked %t listed %d; want [1 2] unmarked listed %d", ids(r.m.results), r.marked(), r.m.choice.listed, wantListed)
			}
		})
	}
}

// projectScoped is one list filtered by the active project: add puts row
// name of project root into the host's store, open reads the surface,
// choose selects row name, selected is the selection, and empty is what
// the surface says when no row is effective for the active project.
type projectScoped struct {
	surface  string
	add      func(h *storeHost, name, root string)
	choose   func(m model, name, root string) model
	selected func(m model) string
	want     func(name, root string) string
	empty    string
}

func projectScopedLists() []projectScoped {
	return []projectScoped{
		{
			surface: "Memory",
			add: func(h *storeHost, name, root string) {
				h.memory = append(slices.Clone(h.memory), store.Memory{Name: name, Scope: "project", ProjectRoot: root, Content: name, Revision: 1})
			},
			choose: func(m model, name, root string) model {
				m.selectedMemoryKey = memoryKey(store.Memory{Name: name, Scope: "project", ProjectRoot: root})
				return m
			},
			selected: func(m model) string { return strings.ReplaceAll(m.selectedMemoryKey, "\x00", "/") },
			want:     func(name, root string) string { return "project/" + name + "/" + root },
			empty:    "No memory sources effective for the active project",
		},
		{
			surface: "Skills",
			add: func(h *storeHost, name, root string) {
				h.skills = append(slices.Clone(h.skills), store.SkillSource{Name: name, Scope: "project", Root: root, Revision: 1})
			},
			choose:   func(m model, name, _ string) model { m.selectedSkillName = name; return m },
			selected: func(m model) string { return m.selectedSkillName },
			want:     func(name, _ string) string { return name },
			empty:    "No skill sources effective for the active project",
		},
	}
}

// Review 27 finding P2 2 (the reviewer's TestShared27Memory) and its Skills
// twin: project p at /a holds project-scoped rows first and second at 1;
// Thread's snapshot waits behind the Connections list and is sent; the
// operator opens the surface, whose list is answered after the snapshot was
// sent, and selects second. Moved: another writer saves p at /b at 2, and
// the snapshot, read then, installs it. The snapshot leaves the list the
// answer wrote, but the active project becomes /b, so neither row is
// shown, the selection clears, and the surface says so, as on main.
// Stayed: the store changes something else at 2, p stays at /a, and second
// stays selected. Five cursor polls then end on the host's store.
func TestASelectionInAListASnapshotLeavesStaysOnlyWhileShownUnderTheActiveProject(t *testing.T) {
	t.Parallel()
	for _, s := range projectScopedLists() {
		for _, moved := range []bool{true, false} {
			t.Run(s.surface+map[bool]string{true: "/Moved", false: "/Stayed"}[moved], func(t *testing.T) {
				h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, projects: []store.Project{{Name: "p", Root: "/a", Revision: 1}}}
				s.add(h, "first", "/a")
				s.add(h, "second", "/a")
				d := drivenClient(t, h)
				if d.m.activeProject != "/a" {
					t.Fatalf("setup: active project %q", d.m.activeProject)
				}
				snapshot := heldThread(t, d, "")
				d.answerAll(d.run(d.m.gotoSurface(s.surface)))
				d.m = s.choose(d.m, "second", "/a").reconcileSelections()
				if got := s.selected(d.m); got != s.want("second", "/a") {
					t.Fatalf("setup: selected %s", got)
				}
				h.sequence, h.next = 2, 2
				if moved {
					h.projects = []store.Project{{Name: "p", Root: "/b", Revision: 2}}
				} else {
					h.rows = append(slices.Clone(h.rows), row("cn_b", "ae_1", "active", "ready"))
				}
				d.answerAll(d.deliver(h.answer(snapshot, "")))
				if shown := shownList(d.m, map[string]piece{"Memory": pieceMemory, "Skills": pieceSkills}[s.surface]); !strings.Contains(shown, "second") {
					t.Fatalf("the snapshot replaced the %s list the answer wrote after it was sent: %s", s.surface, shown)
				}
				content := d.m.View().Content
				if moved {
					if d.m.activeProject != "/b" || s.selected(d.m) != "" || !strings.Contains(content, s.empty) {
						t.Fatalf("p moved to /b: active project %q, selected %q, empty notice shown %t", d.m.activeProject, s.selected(d.m), strings.Contains(content, s.empty))
					}
				} else if d.m.activeProject != "/a" || s.selected(d.m) != s.want("second", "/a") {
					t.Fatalf("p stayed at /a: active project %q, selected %q", d.m.activeProject, s.selected(d.m))
				}
				d.cursorPolls(5)
				if d.m.reads.confirm || d.m.sequence != h.sequence {
					t.Fatalf("after five polls: confirmation owed %t at %d, want none at %d", d.m.reads.confirm, d.m.sequence, h.sequence)
				}
			})
		}
	}
}

// Review 27 finding P3 (the reviewer's TestShared27Fold): asks for a
// snapshot made while it waits are sent as one request, which the host reads
// when it serves it (here at once, at 2), and its window starts at the
// latest ask. At width 100, Waiting holds task 1 and Backlog task 2 at 1;
// the Connections list is held; Thread asks for a snapshot twice, with the
// operator focusing Backlog, which selects task 2, before the second ask
// (Between) or after it (After); another writer then moves task 2 to Waiting
// at 2, and the list is answered. One snapshot is sent, after the list, and,
// served at once, shows sequence 2; a group focused after the latest ask
// stays, one focused before it follows task 2 to Waiting, as an ordinary
// snapshot does. Main sends a snapshot at each ask.
func TestAsksForASnapshotWhileItWaitsAreSentAsOne(t *testing.T) {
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
			focus := func() {
				d.m.surface = "Tasks"
				if d.answerAll(d.deliver(letter("l"))); d.m.taskGroup != store.GroupBacklog || d.m.selectedTaskID != 2 {
					t.Fatalf("setup: l focused %q selecting %d", d.m.taskGroup, d.m.selectedTaskID)
				}
			}
			for ask := range 2 {
				d.m.surface = "Tasks"
				if sent := d.run(d.m.gotoSurface("Thread")); len(sent) != 0 {
					t.Fatalf("ask %d sent %d requests while the list was in flight", ask+1, len(sent))
				}
				if ask == 0 && !after || ask == 1 && after {
					focus()
				}
			}
			h.sequence, h.next = 2, 2
			h.tasks[1].Group = store.GroupWaiting
			released := d.deliver(h.answer(list, ""))
			snapshots := slices.DeleteFunc(slices.Clone(released), func(req response) bool { return req.command != "snapshot" })
			if len(snapshots) != 1 {
				t.Fatalf("the list's answer sent %d snapshots, want the one both asks share", len(snapshots))
			}
			if d.answerAll(released); d.m.sequence != 2 {
				t.Fatalf("the snapshot shows sequence %d, want the store when the host served it, 2", d.m.sequence)
			}
			want := map[bool]string{false: store.GroupWaiting, true: store.GroupBacklog}[after]
			if d.m.taskGroup != want || d.m.selectedTaskID != 2 {
				t.Fatalf("focused %q selecting %d, want %q selecting 2", d.m.taskGroup, d.m.selectedTaskID, want)
			}
		})
	}
}

// The dropped-reads row restored in review 27's check of the shortened
// limits: a typed /connections waits behind the list opening Connections
// and a lost poll drops it unsent. The answer to the list sent before the
// loss, which reaches the host so the next poll takes no recovery snapshot,
// Thread's snapshot, the reads opening Connections again and
// Enter's inspection and grant list, which the operator did not type, all
// leave the row; the answer to /connections typed again ends it.
func TestOnlyAnAnswerToARequestTheOperatorSentEndsTheDroppedReadsRow(t *testing.T) {
	t.Parallel()
	h := &storeHost{sequence: 1, next: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	d := drivenClient(t, h)
	sent := d.run(d.m.gotoSurface("Connections"))
	d.answerAll([]response{sentRequest(t, sent, "list-provider-questions")})
	list := sentRequest(t, sent, "list-connections")
	typed, cmd := typeCommand(t, d.m, "/connections")
	if d.run(typed, cmd); !d.m.reads.typedPending() {
		t.Fatalf("setup: /connections is not waiting (reads %+v)", d.m.reads)
	}
	d.answerAll(d.deliver(refused))
	shown := func(step string, want bool) {
		t.Helper()
		if got := len(d.m.reads.dropped) > 0 && strings.Contains(d.m.View().Content, "/connections dropped"); got != want {
			t.Fatalf("%s: dropped row shown %t, want %t (dropped %v)", step, got, want, d.m.reads.dropped)
		}
	}
	shown("after the loss", true)
	d.answerAll(d.deliver(h.answer(list, "")))
	shown("after the list sent before the loss", true)
	d.answerAll(d.deliver(h.poll(d.m)))
	if snapshots := d.answerAll(d.run(d.m.gotoSurface("Thread"))); snapshots != 1 {
		t.Fatalf("setup: opening Thread took %d snapshots", snapshots)
	}
	shown("after the poll and Thread's snapshot", true)
	d.answerAll(d.run(d.m.gotoSurface("Connections")))
	shown("after opening Connections again", true)
	enter := d.deliver(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !slices.ContainsFunc(enter, func(req response) bool { return req.command == "inspect-connection" }) {
		t.Fatalf("setup: Enter sent %d requests, no inspection", len(enter))
	}
	d.answerAll(enter)
	shown("after Enter's reads", true)
	typed, cmd = typeCommand(t, d.m, "/connections")
	d.answerAll(d.run(typed, cmd))
	shown("after /connections typed again", false)
}
