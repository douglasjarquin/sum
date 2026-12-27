package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the twelfth independent review of the
// ordered reads, and neighbors of each, on the model alone, with readHost
// standing in for the host.

// routineStates lists the routines shown as id=state.
func routineStates(m model) string {
	var out []string
	for _, view := range m.routines {
		out = append(out, view.Routine.RoutineID+"="+view.Routine.State)
	}
	return strings.Join(out, " ")
}

// inspected is the answer to /routine-inspect of routine as the host read
// it, sent with the store sequence m knows.
func inspected(m model, routine store.RoutineView) response {
	return response{command: "routine-inspect", known: m.known, operator: true, losses: m.reads.losses, value: protocol.Response{RoutineView: &routine}}
}

// Review 12 finding P2 1, the reviewer's pause schedule and its delete
// variant, with the answer that waited being the list opening Connections
// or a second snapshot, as on main: a routine inspected while a snapshot is
// held is read before the store pauses or deletes it, and the held snapshot
// is read after. The inspection was answered while the snapshot was in
// flight, so the host may have read it after the snapshot: the snapshot
// moves to its own update position, leaves the inspected routine shown and
// owes a confirmation. The second snapshot, sent after the inspection,
// confirms it, and behind the connection list the next poll takes one;
// either shows the pause or deletion, and the answer that waited never
// applies the inspection again.
func TestAWaitedAnswerRestoresOnlyWhatItReplaces(t *testing.T) {
	for _, waiting := range []string{"ConnectionList", "SecondSnapshot"} {
		for _, change := range []struct {
			name   string
			commit []store.RoutineView
			want   string
		}{
			{"Pause", []store.RoutineView{routineView("rt_a", "paused")}, "rt_a=paused"},
			{"Delete", nil, ""},
		} {
			t.Run(waiting+"/"+change.name, func(t *testing.T) {
				h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
				h.routines = []store.RoutineView{routineView("rt_a", "active")}
				m := heldWithAWaitingAnswer(t, h, waiting)
				m = update(t, m, inspected(m, routineView("rt_a", "active")))
				h.sequence, h.routines = 2, change.commit
				if m = update(t, m, h.answer(t, m)); m.sequence != 2 || routineStates(m) != "rt_a=active" || !m.reads.confirm {
					t.Fatalf("setup: the held snapshot: sequence %d routines %q confirming %t", m.sequence, routineStates(m), m.reads.confirm)
				}
				m = h.serve(t, m)
				settled(t, m)
				if waiting == "ConnectionList" {
					m, _ = cursorPolls(t, h, m, 1)
				}
				if m.sequence != 2 || routineStates(m) != change.want || m.reads.confirm {
					t.Fatalf("the answer that waited put the inspection back: sequence %d routines %q, want %q", m.sequence, routineStates(m), change.want)
				}
				m, snapshots := cursorPolls(t, h, m, 4)
				m.surface = "Routines"
				shown := m.View().Content
				if m.sequence != 2 || routineStates(m) != change.want || snapshots != 0 || strings.Contains(shown, "active") != false || (change.want == "") == strings.Contains(shown, "rt_a") {
					t.Fatalf("after the polls: sequence %d routines %q, %d snapshots\n%s", m.sequence, routineStates(m), snapshots, shown)
				}
			})
		}

		// A newer write to the same key: the routine inspected again after
		// the held snapshot applied, read after the store resumed and revised
		// it, stays shown through the answer that waited. Each state differs,
		// so the first inspection applied again, or the held snapshot's
		// pause, would show.
		t.Run(waiting+"/NewerWriteToTheSameKey", func(t *testing.T) {
			revised := func(state string, revision int64) store.RoutineView {
				view := routineView("rt_a", state)
				view.Routine.CurrentRevision = revision
				return view
			}
			shown := func(m model) string {
				var out []string
				for _, view := range m.routines {
					out = append(out, fmt.Sprintf("%s=%s r%d", view.Routine.RoutineID, view.Routine.State, view.Routine.CurrentRevision))
				}
				return strings.Join(out, " ")
			}
			const newer = "rt_a=enabled r2"
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.routines = []store.RoutineView{revised("enabled", 1)}
			m := heldWithAWaitingAnswer(t, h, waiting)
			m = update(t, m, inspected(m, revised("enabled", 1)))
			h.sequence, h.routines = 2, []store.RoutineView{revised("paused", 1)}
			if m = update(t, m, h.answer(t, m)); shown(m) != "rt_a=enabled r1" || !m.reads.confirm {
				t.Fatalf("setup: the held snapshot: routines %q confirming %t", shown(m), m.reads.confirm)
			}
			h.sequence, h.routines = 3, []store.RoutineView{revised("enabled", 2)}
			if m = update(t, m, inspected(m, revised("enabled", 2))); shown(m) != newer {
				t.Fatalf("setup: the newer inspection: routines %q", shown(m))
			}
			m = h.serve(t, m)
			if shown(m) != newer || m.sequence > 3 {
				t.Fatalf("the answer that waited replaced the newer inspection: sequence %d routines %q", m.sequence, shown(m))
			}
			if m, _ = cursorPolls(t, h, m, 4); m.sequence != 3 || shown(m) != newer {
				t.Fatalf("after the polls: sequence %d routines %q", m.sequence, shown(m))
			}
		})
	}

	// An item delivered before a snapshot that waited was sent is replaced
	// by the snapshot's list, as main, which applies answers in the order
	// they arrive, replaces it too: the host reads in order, so the
	// snapshot, read after the item, includes it. Here the host answers
	// with an older projection on purpose, and the next poll reports what
	// is newer.
	t.Run("AProjectionOlderThanTheItem", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		h.routines = []store.RoutineView{routineView("rt_a", "active")}
		m := readsClientOn(t, h, "cn_a")
		m = heldOpenedList(t, m)
		held := h.answer(t, m)
		h.sequence = 3
		if m = update(t, m, h.poll(m)); m.known != 3 || !m.reads.wanted[readSnapshot] {
			t.Fatalf("setup: the poll: known %d (reads %+v)", m.known, m.reads)
		}
		m = update(t, m, inspected(m, routineView("rt_a", "resumed")))
		m = update(t, m, held)
		h.sequence, h.routines = 2, []store.RoutineView{routineView("rt_a", "paused"), routineView("rt_b", "active")}
		if m = update(t, m, h.answer(t, m)); m.sequence != 2 || routineStates(m) != "rt_a=paused rt_b=active" || m.reads.confirm {
			t.Fatalf("the older projection: sequence %d routines %q", m.sequence, routineStates(m))
		}
		h.sequence = 3
		if m, snapshots := cursorPolls(t, h, m, 4); m.sequence != 3 || snapshots != 1 || routineStates(m) != "rt_a=paused rt_b=active" {
			t.Fatalf("after the polls: sequence %d, %d snapshots, routines %q", m.sequence, snapshots, routineStates(m))
		}
	})

	// A resynchronization replaces the store, so a routine inspected before
	// it is never applied over a snapshot of the new store, whatever their
	// sequences say.
	t.Run("AnItemFromBeforeAResynchronization", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		h.sequence, h.routines = 5, []store.RoutineView{routineView("rt_a", "active")}
		m := readsClientOn(t, h, "cn_a")
		m = heldOpenedList(t, m)
		held := h.answer(t, m)
		m, _ = m.snapshot()
		m = update(t, m, inspected(m, routineView("rt_a", "active")))
		if m = update(t, m, held); m.reads.inFlightKind != readSnapshot {
			t.Fatalf("setup: the snapshot was not sent (reads %+v)", m.reads)
		}
		h.sequence, h.routines = 1, nil
		sentIn := m.history
		if m = update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}}); !m.reads.discard {
			t.Fatalf("setup: the resynchronization did not discard the snapshot in flight (reads %+v)", m.reads)
		}
		// The snapshot was sent before the resynchronization, and the host
		// read it from the new store; sent in the history left, it leaves
		// the update position where the resynchronization put it.
		answer := h.answer(t, m)
		answer.history = sentIn
		if m = update(t, m, answer); routineStates(m) != "" || m.sequence != 0 {
			t.Fatalf("a routine from the replaced store came back: sequence %d routines %q", m.sequence, routineStates(m))
		}
		if m = h.serve(t, m); routineStates(m) != "" || m.sequence != 1 {
			t.Fatalf("the recovery snapshot: sequence %d routines %q", m.sequence, routineStates(m))
		}
	})
}

// heldWithAWaitingAnswer opens the thread, whose snapshot the host has not
// read yet, and asks for the answer that will wait behind it: the list
// opening Connections, whose provider questions are answered, or a second
// snapshot.
func heldWithAWaitingAnswer(t *testing.T, h *readHost, waiting string) model {
	t.Helper()
	m := readsClientOn(t, h, "cn_a")
	if m, _ = m.gotoSurface("Thread"); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("setup: opening the thread sent no snapshot (reads %+v)", m.reads)
	}
	kind := readSnapshot
	if waiting == "ConnectionList" {
		kind = readList
		m, _ = m.gotoSurface("Connections")
		m = update(t, m, response{command: "list-provider-questions", known: m.known, operator: true})
	} else {
		m, _ = m.gotoSurface("Thread")
	}
	if !m.reads.wanted[kind] {
		t.Fatalf("setup: no %s waits (reads %+v)", readCommands[kind], m.reads)
	}
	return m
}

// Review 12 finding P2 2, the reviewer's DelayedView with a selection, and
// the same for every selection reconcileSelections derives from a list or
// board: a snapshot that waited replaces every list and board it carries
// that no answer wrote after it was sent, and the selections are reconciled
// once, against what it leaves.
// The reviewer's schedule shows a Results list the host could not have
// read before the snapshot, which shows the host's newer results instead,
// so the selection falls to the first of them, and the snapshot owes
// nothing more. For every other selection the host's list holds the item
// the operator selects second, after one the client never showed; the
// list is read while the snapshot waits and again while it is in flight,
// so the snapshot leaves it, with the selection, and owes a confirmation,
// which the next poll takes and which keeps the selection too.
func TestAWaitedSnapshotKeepsEverySelectionStillShown(t *testing.T) {
	t.Run("ReviewersDelayedView", func(t *testing.T) {
		summaries := []store.Result{{ID: 1, Kind: "summary", Content: "the first summary"}, {ID: 2, Kind: "summary", Content: "the second summary"}}
		var notes []store.Result
		for id := int64(102); id >= 3; id-- {
			notes = append(notes, store.Result{ID: id, Kind: "note", Content: fmt.Sprintf("note %d", id)})
		}
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		h.results = summaries
		m := readsClientOn(t, h, "cn_a")
		m = heldOpenedList(t, m)
		held := h.answer(t, m)
		h.sequence, h.results, h.truncated = 2, notes, true
		if m = update(t, m, h.poll(m)); !m.reads.wanted[readSnapshot] {
			t.Fatalf("setup: the snapshot is not waiting (reads %+v)", m.reads)
		}
		m, _ = typeCommand(t, m, "/view-open summaries")
		m = update(t, m, answering(m, response{command: "open-view", interactive: true, known: m.known, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: summaries}}))
		opened, _ := m.gotoSurface("Results")
		m = update(t, opened, answering(opened, response{command: "list-results", known: opened.known, value: protocol.Response{Results: summaries}}))
		if m = update(t, m, letter("j")); m.selectedResultID != 2 {
			t.Fatalf("setup: j selected %d", m.selectedResultID)
		}
		m = update(t, m, held)
		m = h.serve(t, m)
		if m.selectedResultID != 102 || !slices.Equal(resultIDs(m.results), resultIDs(notes)) || !m.resultsTruncated || m.sequence != 2 || m.reads.confirm {
			t.Fatalf("the snapshot that waited: selected %d results %v truncated %t sequence %d confirming %t", m.selectedResultID, resultIDs(m.results), m.resultsTruncated, m.sequence, m.reads.confirm)
		}
		m, snapshots := cursorPolls(t, h, m, 4)
		if m.sequence != 2 || !slices.Equal(resultIDs(m.results), resultIDs(notes)) || !m.resultsTruncated || snapshots != 0 {
			t.Fatalf("after the polls: sequence %d selected %d results %v truncated %t, %d snapshots", m.sequence, m.selectedResultID, resultIDs(m.results), m.resultsTruncated, snapshots)
		}
	})

	task := func(id int64, group string) store.WorkTask {
		return store.WorkTask{ID: id, Title: fmt.Sprintf("task %d", id), Lifecycle: group, Group: group}
	}
	routine := func(id string) store.RoutineView { return routineView(id, "active") }
	twoActions := store.View{Name: "chosen", KindFilter: "note", Spec: store.CustomViewSpec{Actions: []string{"first", "second"}}}
	for _, schedule := range []struct {
		name string
		// host is what the snapshot carries; kept answers, while the
		// snapshot waits, with the item the operator then selects
		// (selected) second; field is the selection or focus.
		host     func(h *readHost)
		kept     func(known int64) response
		selected func(m model) model
		field    func(m model) string
		want     string
	}{
		{
			name: "Results",
			host: func(h *readHost) { h.results = []store.Result{{ID: 9, Kind: "note"}, {ID: 1}, {ID: 2}} },
			kept: func(known int64) response {
				return response{command: "list-results", known: known, value: protocol.Response{Results: []store.Result{{ID: 1}, {ID: 2}}}}
			},
			selected: func(m model) model { m.selectedResultID = 2; return m },
			field:    func(m model) string { return fmt.Sprint(m.selectedResultID) },
			want:     "2",
		},
		{
			// Below 120 columns the focused group follows the selected task.
			name: "TasksAndTheirGroup",
			host: func(h *readHost) {
				h.board = &store.Board{Waiting: []store.WorkTask{task(9, store.GroupWaiting), task(1, store.GroupWaiting)}, Backlog: []store.WorkTask{task(2, store.GroupBacklog)}}
			},
			kept: func(known int64) response {
				return response{command: "board", known: known, value: protocol.Response{Board: &store.Board{Waiting: []store.WorkTask{task(1, store.GroupWaiting)}, Backlog: []store.WorkTask{task(2, store.GroupBacklog)}}}}
			},
			selected: func(m model) model { m.selectedTaskID = 2; return m.reconcileSelections() },
			field:    func(m model) string { return fmt.Sprint(m.selectedTaskID, " ", m.taskGroup) },
			want:     "2 backlog",
		},
		{
			name: "Routines",
			host: func(h *readHost) { h.routines = []store.RoutineView{routine("rt_9"), routine("rt_1"), routine("rt_2")} },
			kept: func(known int64) response {
				return response{command: "routine-list", known: known, value: protocol.Response{RoutineViews: []store.RoutineView{routine("rt_1"), routine("rt_2")}}}
			},
			selected: func(m model) model { m.selectedRoutineID = "rt_2"; return m },
			field:    func(m model) string { return m.selectedRoutineID },
			want:     "rt_2",
		},
		{
			name: "ProviderQuestions",
			host: func(h *readHost) {
				h.questions = []store.ProviderQuestion{question("pq_9", "pending"), question("pq_1", "pending"), question("pq_2", "pending")}
			},
			kept: func(known int64) response {
				return response{command: "list-provider-questions", known: known, value: protocol.Response{ProviderQuestions: []store.ProviderQuestion{question("pq_1", "pending"), question("pq_2", "pending")}}}
			},
			selected: func(m model) model { m.selectedQuestionID = "pq_2"; return m },
			field:    func(m model) string { return m.selectedQuestionID },
			want:     "pq_2",
		},
		{
			// The view's action follows the selected view.
			name: "ViewsAndTheirAction",
			host: func(h *readHost) { h.views = []store.View{{Name: "other"}, {Name: "first"}, twoActions} },
			kept: func(known int64) response {
				return response{command: "list-views", known: known, value: protocol.Response{Views: []store.View{{Name: "first"}, twoActions}}}
			},
			selected: func(m model) model { m.selectedViewName, m.selectedViewActionIndex = "chosen", 1; return m },
			field:    func(m model) string { return fmt.Sprint(m.selectedViewName, " ", m.selectedViewActionIndex) },
			want:     "chosen 1",
		},
		{
			name: "Memory",
			host: func(h *readHost) {
				h.memory = []store.Memory{{Name: "other", Scope: "global"}, {Name: "first", Scope: "global"}, {Name: "chosen", Scope: "global"}}
			},
			kept: func(known int64) response {
				return response{command: "list-memory-sources", known: known, value: protocol.Response{Memories: []store.Memory{{Name: "first", Scope: "global"}, {Name: "chosen", Scope: "global"}}}}
			},
			selected: func(m model) model {
				m.selectedMemoryKey = memoryKey(store.Memory{Name: "chosen", Scope: "global"})
				return m
			},
			field: func(m model) string { return strings.ReplaceAll(m.selectedMemoryKey, "\x00", "/") },
			want:  "global/chosen/",
		},
		{
			name: "Skills",
			host: func(h *readHost) {
				h.skills = []store.SkillSource{{Name: "other", Root: "/other"}, {Name: "first", Root: "/first"}, {Name: "chosen", Root: "/chosen"}}
			},
			kept: func(known int64) response {
				return response{command: "list-skill-sources", known: known, value: protocol.Response{SkillSources: []store.SkillSource{{Name: "first", Root: "/first"}, {Name: "chosen", Root: "/chosen"}}}}
			},
			selected: func(m model) model { m.selectedSkillName = "chosen"; return m },
			field:    func(m model) string { return m.selectedSkillName },
			want:     "chosen",
		},
		{
			name: "Projects",
			host: func(h *readHost) {
				h.projects = []store.Project{{Name: "other", Root: "/other"}, {Name: "first", Root: "/first"}, {Name: "chosen", Root: "/chosen"}}
			},
			kept: func(known int64) response {
				return response{command: "list-projects", known: known, value: protocol.Response{Projects: []store.Project{{Name: "first", Root: "/first"}, {Name: "chosen", Root: "/chosen"}}}}
			},
			selected: func(m model) model { m.activeProject = "/chosen"; return m },
			field:    func(m model) string { return m.activeProject },
			want:     "/chosen",
		},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			schedule.host(h)
			m := readsClientOn(t, h, "cn_a")
			m.width = 100
			m = heldOpenedList(t, m)
			held := h.answer(t, m)
			if m = advanceAndPoll(t, h, m); !m.reads.wanted[readSnapshot] {
				t.Fatalf("setup: the snapshot is not waiting (reads %+v)", m.reads)
			}
			m = schedule.selected(update(t, m, schedule.kept(m.known)))
			if got := schedule.field(m); got != schedule.want {
				t.Fatalf("setup: selected %q", got)
			}
			m = update(t, m, held)
			if m = update(t, m, schedule.kept(m.known)); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
				t.Fatalf("setup: the snapshot is not in flight (reads %+v)", m.reads)
			}
			m = h.serve(t, m)
			settled(t, m)
			if got := schedule.field(m); got != schedule.want || !m.reads.confirm {
				t.Fatalf("the snapshot that waited changed the selection to %q from %q, confirming %t", got, schedule.want, m.reads.confirm)
			}
			if m, snapshots := cursorPolls(t, h, m, 4); schedule.field(m) != schedule.want || snapshots != 1 {
				t.Fatalf("after the polls: selection %q, %d snapshots; want %q, 1", schedule.field(m), snapshots, schedule.want)
			}
		})
	}
}

// Review 12 finding P2 3, each of the reviewer's schedules and neighbors:
// the typed reads a loss drops are named on a row of their own, beside the
// notice, until the host answers a request the operator sent after the
// loss. Answers to requests sent before it, a confirmed identity, a late
// snapshot's rejection, transport error or success, and the snapshots the
// client asks for itself, each set the notice as they do on main and leave
// the row; a change's failure and the recovery warning keep the notice row.
// A read the operator replaces with a newer one of another connection ends
// without being named.
func TestTheDroppedReadsStayNamedUntilTheOperatorIsAnswered(t *testing.T) {
	t.Parallel()
	grants := "/connection-grants dropped: the host was lost; type it again"
	both := "/connections and /connection-grants dropped: the host was lost; type them again"
	transport := errors.New("connection refused")
	named := func(t *testing.T, m model, want, step string) {
		t.Helper()
		if m.reads.droppedRow(79) != want || !strings.Contains(m.View().Content, want) {
			t.Fatalf("%s: dropped row %q, want %q; notice %q\n%s", step, m.reads.droppedRow(79), want, m.notice, m.View().Content)
		}
	}
	// queued holds the snapshot opening the thread and types reads behind it.
	queued := func(t *testing.T, h *readHost, typed ...string) model {
		t.Helper()
		m := readsClientOn(t, h, "cn_a")
		m.width = 80
		m, _ = m.gotoSurface("Thread")
		for _, text := range typed {
			m, _ = typeCommand(t, m, text)
		}
		if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot || !m.reads.typedPending() {
			t.Fatalf("setup: the typed reads are not waiting behind the snapshot (reads %+v)", m.reads)
		}
		return m
	}

	t.Run("IdentityConfirmedBeforeTheLoss", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := queued(t, h, "/connection-grants cn_a")
		m, cmd := typeCommand(t, m, "/connection-oauth-confirm cn_a at_test accept")
		confirm, ok := cmd().(response)
		if !ok || confirm.command != "confirm-connection-identity" || !confirm.operator {
			t.Fatalf("setup: the confirmation was not sent: %+v", confirm)
		}
		m = update(t, m, refused)
		named(t, m, grants, "after the loss")
		binding := store.IdentityBinding{State: store.IdentityBindingBound, WorkspaceID: "ws_1", WorkspaceName: "Research", AccountID: "member_1"}
		confirm.err, confirm.value = nil, protocol.Response{OAuthIdentityBinding: &binding}
		if m = update(t, m, confirm); !strings.HasPrefix(m.notice, "Connection bound to workspace Research") {
			t.Fatalf("the confirmation's outcome is not the notice: %q", m.notice)
		}
		named(t, m, grants, "after the confirmation")
	})

	for _, late := range []struct {
		name   string
		losses int
		err    error
		notice string
	}{
		{"LateSnapshotRejected", 1, &protocol.Rejection{Message: "database is locked"}, "database is locked"},
		{"LateSnapshotTransportError", 1, transport, "connection refused"},
		{"TwoFailedPollsThenLateSuccess", 2, nil, ""},
		{"OneFailedPollThenLateSuccess", 1, nil, ""},
	} {
		t.Run(late.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row(fullID, "ae_1", "active", "ready"))
			m := queued(t, h, "/connections", "/connection-grants "+fullID)
			answer := h.answer(t, m)
			for range late.losses {
				m = update(t, m, refused)
			}
			named(t, m, both, "after the loss")
			if late.err != nil {
				answer.err, answer.value = late.err, protocol.Response{}
			}
			if m = update(t, m, answer); m.notice != late.notice {
				t.Fatalf("the late answer: notice %q, want %q", m.notice, late.notice)
			}
			named(t, m, both, "after the late answer")
			for poll := range 3 {
				m = h.serve(t, update(t, m, emptyPoll()))
				named(t, m, both, fmt.Sprintf("poll %d", poll+1))
			}
		})
	}

	t.Run("ChangeFailureAndRecoveryWarningKeepTheNotice", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := queued(t, h, "/connection-grants cn_a")
		if m = lostAck(t, m, "cn_a"); m.notice != "connection refused" || m.detachedMutation == "" {
			t.Fatalf("the lost acknowledgement: notice %q detached %q", m.notice, m.detachedMutation)
		}
		named(t, m, grants, "after the lost acknowledgement")
		m = update(t, m, h.answer(t, m))
		if m = h.serve(t, update(t, m, emptyPoll())); !strings.Contains(m.notice, "authoritative host projection resynchronized") {
			t.Fatalf("the recovery snapshot: notice %q", m.notice)
		}
		named(t, m, grants, "after the recovery snapshot")
	})

	// The replacement event: the answer to a request the operator sent
	// after the loss, successful or not, removes the row; an answer to one
	// the client sent itself, or the operator sent before, does not.
	t.Run("AnsweredAfterTheLoss", func(t *testing.T) {
		for _, answer := range []struct {
			name   string
			msg    func(m model) response
			stays  bool
			reason string
		}{
			{"BoardRequestedAfter", func(m model) response {
				return response{command: "board", operator: true, losses: m.reads.losses, value: protocol.Response{Board: &store.Board{}}}
			}, false, "the operator's board read after the loss"},
			{"RejectedAfter", func(m model) response {
				return response{command: "list-results", operator: true, losses: m.reads.losses, err: &protocol.Rejection{Message: "database is locked"}}
			}, false, "a rejection of a request sent after the loss"},
			{"BoardRequestedBefore", func(m model) response {
				return response{command: "board", operator: true, losses: m.reads.losses - 1, value: protocol.Response{Board: &store.Board{}}}
			}, true, "an answer to a request sent before the loss"},
			{"ClientSnapshotAfter", func(m model) response {
				return response{command: "inspect-result", losses: m.reads.losses, value: protocol.Response{}}
			}, true, "an answer to a request the operator did not make"},
		} {
			t.Run(answer.name, func(t *testing.T) {
				h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
				m := queued(t, h, "/connection-grants cn_a")
				m = update(t, m, refused)
				named(t, m, grants, "after the loss")
				m = update(t, m, answer.msg(m))
				if stays := m.reads.droppedRow(79) != ""; stays != answer.stays {
					t.Fatalf("%s: the row stays %t", answer.reason, stays)
				}
			})
		}
		// A second loss before the operator's answer arrives names its own
		// dropped read too, and the answer, sent between the losses, leaves
		// both named.
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := queued(t, h, "/connection-grants cn_a")
		m = update(t, m, refused)
		between := response{command: "board", operator: true, losses: m.reads.losses, value: protocol.Response{Board: &store.Board{}}}
		m, _ = typeCommand(t, m, "/connections")
		m = update(t, m, refused)
		if m = update(t, m, between); m.reads.droppedRow(79) != "/connection-grants and /connections dropped: the host was lost; type them again" {
			t.Fatalf("an answer sent between two losses: dropped row %q", m.reads.droppedRow(79))
		}
	})

	// Enter on another connection replaces a typed grant read waiting for
	// the first: the operator's newer read is pending in its place, and the
	// replaced one is never named, then or at a later loss.
	t.Run("SupersededByTheOperator", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row("cn_b", "ae_1", "active", "ready"))
		m := queued(t, h, "/connection-grants cn_a")
		m.surface, m.bodyFocus = "Connections", true
		m = update(t, m, letter("j"))
		if m = update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter}); m.reads.grantTarget != "cn_b" || m.reads.origin[readGrants] != readAsked || m.reads.typedPending() {
			t.Fatalf("Enter did not replace the typed read: target %q (reads %+v)", m.reads.grantTarget, m.reads)
		}
		if m = update(t, m, refused); m.reads.droppedRow(79) != "" || strings.Contains(m.View().Content, "dropped") {
			t.Fatalf("a replaced read was named: %q", m.reads.droppedRow(79))
		}
	})

	// The row fits 80 columns beside any notice, and narrower terminals
	// shorten it, saying what was cut: first the advice, then all names but
	// the first, counted, then every name, counted.
	t.Run("Widths", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row(fullID, "ae_1", "active", "ready"))
		m := queued(t, h, "/connections", "/connection-grants "+fullID)
		m = update(t, m, refused)
		m.notice = strings.Repeat("a long notice that fills the row ", 4)
		lines := strings.Split(m.View().Content, "\n")
		footer := lines[len(lines)-3:]
		if !strings.HasPrefix(footer[0], "a long notice") || footer[1] != both || !strings.HasPrefix(footer[2], "Enter send") {
			t.Fatalf("the footer at 80 columns:\n%s", strings.Join(footer, "\n"))
		}
		for width, want := range map[int]string{
			79: both,
			64: "/connections and /connection-grants dropped: the host was lost",
			50: "/connections and 1 more dropped: the host was lost",
			30: "2 typed reads dropped",
		} {
			if got := m.reads.droppedRow(width); got != want || lipgloss.Width(got) > width {
				t.Errorf("at %d columns: %q, want %q", width, got, want)
			}
		}
		m.reads.dropped = m.reads.dropped[1:]
		if got := m.reads.droppedRow(20); got != "a typed read dropped" {
			t.Errorf("one read at 20 columns: %q", got)
		}
	})
}
