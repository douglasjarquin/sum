package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the seventh independent review of the
// ordered reads, on the model alone, with readHost standing in for the
// host, and state that after a rejected recovery snapshot the client
// behaves as main does: no poll with no update sends a snapshot, and such a
// poll changes nothing but connection state.

func letter(text string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: rune(text[0]), Text: text}
}

// hostRequests runs cmd's host requests, never the poll tick, against the
// test client's missing socket and returns the command of each.
func hostRequests(cmd tea.Cmd) []string {
	if cmd == nil || isPollTick(cmd) {
		return nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var commands []string
		for _, each := range msg {
			commands = append(commands, hostRequests(each)...)
		}
		return commands
	case response:
		return []string{msg.command}
	}
	return nil
}

// lostRecovery loses a poll and has the host reject the recovery snapshot
// the reconnection asks for, then lets the host answer snapshots again.
func lostRecovery(t *testing.T, h *readHost, m model) model {
	t.Helper()
	m = update(t, m, pollResponse{err: errors.New("connection refused")})
	h.fail["snapshot"] = &protocol.Rejection{Message: "database is locked"}
	if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("setup: the reconnection asked for no snapshot (reads %+v)", m.reads)
	}
	if m = h.serve(t, m); !m.reads.rowsFailed {
		t.Fatalf("setup: the recovery snapshot was not rejected (reads %+v)", m.reads)
	}
	delete(h.fail, "snapshot")
	return m
}

// Review 7 finding P2, the reviewer's TestReviewFocus, as on main: below
// 120 columns, a task group the operator moves to after a rejected recovery
// snapshot stays focused through polls with no update, and the next l moves
// on from it.
func TestARejectedRecoverySnapshotLeavesTheTaskGroupTheOperatorChose(t *testing.T) {
	waiting := store.WorkTask{ID: 1, Title: "a waiting task", Lifecycle: "waiting", Group: store.GroupWaiting}
	board := &store.Board{Waiting: []store.WorkTask{waiting}}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence, h.board = 9, board
	m := readsClientOn(t, h, "cn_a")
	m.width = 100
	m = lostRecovery(t, h, m)
	m, _ = m.gotoSurface("Tasks")
	m = update(t, m, response{command: "board", value: protocol.Response{Board: board}})
	m = update(t, m, letter("l"))
	focused := func(m model) bool {
		return m.taskGroup == store.GroupBacklog && m.selectedTaskID == waiting.ID && strings.Contains(m.View().Content, "focused group Backlog (0)")
	}
	if !focused(m) {
		t.Fatalf("setup: l did not focus the empty Backlog: group %q selected %d\n%s", m.taskGroup, m.selectedTaskID, m.View().Content)
	}
	for poll := range 4 {
		if m = quietPoll(t, h, m); !focused(m) {
			t.Fatalf("poll %d moved the focused group: group %q\n%s", poll+1, m.taskGroup, m.View().Content)
		}
	}
	if m = update(t, m, letter("l")); m.taskGroup != store.GroupQueued {
		t.Fatalf("the next l focused %q, not Queued", m.taskGroup)
	}
}

// Review 7 finding P2, the reviewer's TestReviewWindow, as on main: a board
// the operator reads after a rejected recovery snapshot, in which a done
// task has aged into history, stays shown through polls with no update. The
// host's snapshot still holds the task as done, but no poll reads it.
func TestARejectedRecoverySnapshotLeavesTheBoardTheOperatorRead(t *testing.T) {
	done := store.WorkTask{ID: 1, Title: "a closed task", Lifecycle: "done", Group: store.GroupDone}
	aged := done
	aged.Group = store.GroupHistory
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence, h.board = 9, &store.Board{Done: []store.WorkTask{done}}
	m := readsClientOn(t, h, "cn_a")
	m.width = 160
	m = lostRecovery(t, h, m)
	m, _ = m.gotoSurface("Tasks")
	m = update(t, m, response{command: "board", value: protocol.Response{Board: &store.Board{History: []store.WorkTask{aged}}}})
	aging := func(m model) bool {
		return m.board != nil && len(m.board.History) == 1 && len(m.board.Done) == 0 && strings.Contains(m.View().Content, "Facts · group history")
	}
	if !aging(m) {
		t.Fatalf("setup: the board read does not show the task in history:\n%s", m.View().Content)
	}
	for poll := range 3 {
		if m = quietPoll(t, h, m); !aging(m) {
			t.Fatalf("poll %d put the task back:\n%s", poll+1, m.View().Content)
		}
	}
}

// After a host loss and a rejected recovery snapshot the client sends no
// other snapshot on its own, as on main, through polls with no update,
// navigation to Results and Tasks with a change of task group, a saved
// view, and a board answer that arrives late. Each of those polls changes
// only connection state: the rows it reads again, and nothing else the
// model holds. The acknowledgement the loss made unknown stays unknown, and
// the sequence stays where it was, until an update or the operator's
// refresh asks for a snapshot.
func TestAfterARejectedRecoverySnapshotQuietPollsChangeOnlyConnectionState(t *testing.T) {
	t.Parallel()
	summary := store.Result{ID: 1, Kind: "summary", Content: "a summary"}
	note := store.Result{ID: 2, Kind: "note", Content: "a note"}
	waiting := store.WorkTask{ID: 1, Title: "a waiting task", Lifecycle: "waiting", Group: store.GroupWaiting}
	board := &store.Board{Waiting: []store.WorkTask{waiting}}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence, h.results, h.board = 9, []store.Result{summary, note}, board
	h.custody["cn_a"] = "ready"
	m := readsClientOn(t, h, "cn_a")
	m.width = 100
	now := time.Unix(1_800_000_000, 0)
	m.clock = func() time.Time { return now }
	// Inspection and grant targets, so each applied list reads them again.
	m, _ = m.wantRead(readInspection, "cn_a")
	m, _ = m.wantRead(readGrants, "cn_a")
	m = h.serve(t, m)
	m = rejectedRecovery(t, h, m)
	rejected := m.reads.token
	delete(h.fail, "snapshot")
	// What the host would send in a snapshot now differs from what the
	// client shows, so a snapshot read by a quiet poll would show.
	h.connections = []store.Connection{row("cn_a", "ae_1", "active", "reauth_required")}
	added := store.Result{ID: 3, Kind: "summary", Content: "a new summary"}
	h.results = []store.Result{note, added}
	h.board = &store.Board{Backlog: []store.WorkTask{{ID: 2, Title: "a backlog task", Lifecycle: "backlog", Group: store.GroupBacklog}}}

	// sent checks that, since the rejected snapshot, the client has asked
	// for no snapshot and has none in flight. Every snapshot is a read sent
	// through the slot (sendRead), one per token.
	kinds := map[uint64]readKind{}
	sent := func(t *testing.T, m model, step string) {
		t.Helper()
		if m.reads.inFlight {
			kinds[m.reads.token] = m.reads.inFlightKind
		}
		if m.reads.wanted[readSnapshot] {
			t.Fatalf("%s: a snapshot is wanted (reads %+v)", step, m.reads)
		}
		for token, kind := range kinds {
			if token > rejected && kind == readSnapshot {
				t.Fatalf("%s: read %d after the rejected recovery snapshot is a snapshot", step, token)
			}
		}
	}
	// quiet delivers three polls with no update, a minute apart, so each
	// reads the rows and then the targets again. After the poll and after
	// each answer it checks that nothing but connection state changed and
	// that the only request sent is the read now in flight.
	quiet := func(t *testing.T, m model, step string) model {
		t.Helper()
		for poll := range 3 {
			now = now.Add(idleRefreshInterval)
			before := otherThanConnectionState(m)
			msg := tea.Msg(emptyPoll())
			for reads := 0; ; reads++ {
				next, cmd := m.Update(msg)
				m = next.(model)
				sent(t, m, step)
				if after := otherThanConnectionState(m); after != before {
					t.Fatalf("%s: poll %d, after %d reads, changed more than connection state:\nbefore %s\nafter  %s", step, poll+1, reads, before, after)
				}
				requests := hostRequests(cmd)
				if len(requests) > 1 || (len(requests) == 1 && (!m.reads.inFlight || requests[0] != readCommands[m.reads.inFlightKind])) {
					t.Fatalf("%s: poll %d, after %d reads, sent %v, not the read in flight (reads %+v)", step, poll+1, reads, requests, m.reads)
				}
				if !m.reads.inFlight {
					if reads < 3 {
						t.Fatalf("%s: poll %d read %d times, not the rows and both targets", step, poll+1, reads)
					}
					break
				}
				msg = h.answer(t, m)
			}
			if m.sequence != 9 || m.detachedMutation == "" || !strings.Contains(headerLine(m), "acknowledgment unknown") {
				t.Fatalf("%s: poll %d: sequence %d detached %q header %q", step, poll+1, m.sequence, m.detachedMutation, headerLine(m))
			}
		}
		return m
	}
	step := func(t *testing.T, m model, name string, msg tea.Msg) model {
		t.Helper()
		m = update(t, m, msg)
		sent(t, m, name)
		return m
	}

	m = quiet(t, m, "after the rejection")
	if m.reads.rowsFailed || m.connections[0].HealthState != "reauth_required" {
		t.Fatalf("the quiet polls did not read the rows again: rows failed %t connections %+v", m.reads.rowsFailed, m.connections)
	}

	m, _ = m.gotoSurface("Results")
	sent(t, m, "Results")
	m = step(t, m, "Results", response{command: "list-results", value: protocol.Response{Results: []store.Result{summary, note}}})
	m.selectedResultID = note.ID
	m = quiet(t, m, "Results")
	if len(m.results) != 2 || m.selectedResultID != note.ID {
		t.Fatalf("Results: results %+v selected %d", m.results, m.selectedResultID)
	}

	m, _ = m.gotoSurface("Tasks")
	sent(t, m, "Tasks")
	late := response{command: "board", value: protocol.Response{Board: board}}
	m = step(t, m, "Tasks", response{command: "board", value: protocol.Response{Board: board}})
	m = step(t, m, "Tasks", letter("l"))
	m = quiet(t, m, "Tasks")
	if m.taskGroup != store.GroupBacklog || !strings.Contains(m.View().Content, "focused group Backlog (0)") {
		t.Fatalf("Tasks: group %q\n%s", m.taskGroup, m.View().Content)
	}

	m, _ = m.gotoSurface("Results")
	sent(t, m, "saved view")
	m, open := chosen(m, response{command: "open-view", interactive: true, value: protocol.Response{View: &store.View{Name: "summaries", KindFilter: "summary"}, Results: []store.Result{summary}}})
	m = step(t, m, "saved view", open)
	m.selectedResultID = summary.ID
	m = quiet(t, m, "saved view")
	if m.view == nil || len(m.results) != 1 || m.results[0].ID != summary.ID || m.selectedResultID != summary.ID {
		t.Fatalf("saved view: view %+v results %+v selected %d", m.view, m.results, m.selectedResultID)
	}

	m = step(t, m, "late board", late)
	m = quiet(t, m, "late board")
	if m.board == nil || len(m.board.Waiting) != 1 || len(m.board.Backlog) != 0 {
		t.Fatalf("late board: %+v", m.board)
	}

	// The operator's refresh is what takes the snapshot, and resolves the
	// acknowledgement. The snapshot leaves the saved view's rows, and the
	// client reads the view again, which shows the summary committed since
	// (main shows the snapshot's results instead).
	if m = update(t, m, ctrlKey('r')); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("Ctrl+R sent no snapshot (reads %+v)", m.reads)
	}
	if m = h.serve(t, m); m.detachedMutation != "" || m.sequence != 9 || len(m.results) != 1 || m.results[0].ID != added.ID || m.view == nil || m.view.Name != "summaries" {
		t.Fatalf("the refresh: detached %q sequence %d results %+v", m.detachedMutation, m.sequence, m.results)
	}
}
