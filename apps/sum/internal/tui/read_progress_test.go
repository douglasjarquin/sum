package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the tenth independent review of the
// ordered reads, on the model alone, with readHost standing in for the
// host.

// cursorPolls delivers count polls from the client's own cursor, answering
// every read each one sends, and returns how many snapshots were answered.
func cursorPolls(t *testing.T, h *readHost, m model, count int) (model, int) {
	t.Helper()
	snapshots := 0
	for range count {
		m = update(t, m, h.poll(m))
		for range 16 {
			if !m.reads.inFlight {
				break
			}
			if m.reads.inFlightKind == readSnapshot {
				snapshots++
			}
			m = update(t, m, h.answer(t, m))
		}
	}
	settled(t, m)
	return m, snapshots
}

// Review 10 finding P2 1, the reviewer's TestLostResult, as on main: a
// snapshot that waited behind the list opening Connections, while the
// store changed after a results, board or routine answer applied meanwhile,
// replaces what that answer wrote, which is known to include only the
// sequence it was read at, so it shows the change at once, moves the cursor
// to it, and settles the unknown acknowledgement; no poll takes another
// snapshot. The notice an answer set while the snapshot waited stays.
func TestAWaitedSnapshotShowsAChangeAfterAnAnswerItWouldKeep(t *testing.T) {
	first, second, third := store.Result{ID: 1, Kind: "note"}, store.Result{ID: 2, Kind: "note"}, store.Result{ID: 3, Kind: "note"}
	task := func(id int64) store.WorkTask {
		return store.WorkTask{ID: id, Title: "a task", Lifecycle: "waiting", Group: store.GroupWaiting}
	}
	routine := func(id, state string) store.RoutineView {
		return store.RoutineView{Routine: store.Routine{RoutineID: id, State: state}}
	}
	for _, schedule := range []struct {
		name string
		// answered is the answer the client applies while the snapshot
		// waits, from the host at sequence 2; commit changes the host at
		// sequence 3; shown is what the client shows of it.
		answered func(h *readHost, known int64) response
		commit   func(h *readHost)
		shown    func(m model) string
		after    string
	}{
		{
			name: "Results",
			answered: func(h *readHost, known int64) response {
				h.results = []store.Result{second, first}
				return response{command: "list-results", known: known, value: protocol.Response{Results: h.results}}
			},
			commit: func(h *readHost) { h.results = []store.Result{third, second, first} },
			shown:  func(m model) string { return fmt.Sprint(resultIDs(m.results)) },
			after:  "[3 2 1]",
		},
		{
			name: "Board",
			answered: func(h *readHost, known int64) response {
				h.board = &store.Board{Waiting: []store.WorkTask{task(1)}}
				return response{command: "board", known: known, value: protocol.Response{Board: h.board}}
			},
			commit: func(h *readHost) { h.board = &store.Board{Waiting: []store.WorkTask{task(1), task(2)}} },
			shown: func(m model) string {
				if m.board == nil {
					return ""
				}
				var ids []int64
				for _, task := range m.board.Waiting {
					ids = append(ids, task.ID)
				}
				return fmt.Sprint(ids)
			},
			after: "[1 2]",
		},
		{
			name: "RoutineUpsert",
			answered: func(h *readHost, known int64) response {
				h.routines = []store.RoutineView{routine("rt_a", "active")}
				view := h.routines[0]
				return response{command: "routine-inspect", known: known, value: protocol.Response{RoutineView: &view}}
			},
			commit: func(h *readHost) { h.routines = []store.RoutineView{routine("rt_a", "paused")} },
			shown: func(m model) string {
				var states []string
				for _, view := range m.routines {
					states = append(states, view.Routine.State)
				}
				return strings.Join(states, " ")
			},
			after: "paused",
		},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.results = []store.Result{first}
			m := readsClientOn(t, h, "cn_a")
			m.detachedMutation = "pause-connection was not acknowledged by the host"
			m = heldOpenedList(t, m)
			held := h.answer(t, m)
			h.sequence = 2
			if m = update(t, m, h.poll(m)); m.reads.inFlightKind != readList || !m.reads.wanted[readSnapshot] {
				t.Fatalf("setup: the snapshot is not waiting behind the list (reads %+v)", m.reads)
			}
			m = update(t, m, schedule.answered(h, m.known))
			h.sequence = 3
			schedule.commit(h)
			m = h.serve(t, update(t, m, held))
			settled(t, m)
			if m.sequence != 3 || schedule.shown(m) != schedule.after || m.detachedMutation != "" || m.notice != "" {
				t.Fatalf("after the waited snapshot: sequence %d shown %q detached %q notice %q", m.sequence, schedule.shown(m), m.detachedMutation, m.notice)
			}
			m, snapshots := cursorPolls(t, h, m, 4)
			if m.sequence != 3 || schedule.shown(m) != schedule.after || snapshots != 0 {
				t.Fatalf("after the polls: sequence %d shown %q, %d snapshots", m.sequence, schedule.shown(m), snapshots)
			}
		})
	}
}

// An answer to a request sent before a resynchronization numbered its
// sequence in the store the host replaced, so it is known to include no
// position of the new store, and a snapshot that waited after it replaces
// what it wrote: the new store's results show at once, at the snapshot's
// sequence, and no poll takes another snapshot. Review 15's regression
// inserts a poll that rebuilds the client's sequence in the new store before
// the old answer arrives, so the old answer's sequence and the snapshot's
// compare as if from one store.
func TestAWaitedSnapshotAfterAResynchronizationReplacesAnOlderAnswer(t *testing.T) {
	for _, rebuilt := range []bool{false, true} {
		t.Run(map[bool]string{false: "Resynchronized", true: "PollRebuildsTheSequence"}[rebuilt], func(t *testing.T) {
			old, added := store.Result{ID: 7, Kind: "note"}, store.Result{ID: 1, Kind: "note"}
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.sequence = 5
			h.results = []store.Result{old}
			m := readsClientOn(t, h, "cn_a")
			m = heldOpenedList(t, m)
			held := h.answer(t, m)
			results := response{command: "list-results", history: m.history, known: m.known, value: protocol.Response{Results: []store.Result{old}}}
			h.sequence, h.results = 2, []store.Result{added}
			if m = update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}}); !m.reads.wanted[readSnapshot] {
				t.Fatalf("setup: the resynchronization asked for no snapshot (reads %+v)", m.reads)
			}
			if rebuilt {
				if m = update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{{Sequence: 1}, {Sequence: 2}}}}); m.known != 2 {
					t.Fatalf("setup: the poll rebuilt known %d", m.known)
				}
			}
			if m = update(t, m, results); fmt.Sprint(resultIDs(m.results)) != "[7]" {
				t.Fatalf("setup: the late list shows results %v", resultIDs(m.results))
			}
			m = h.serve(t, update(t, m, held))
			if m.sequence != 2 || fmt.Sprint(resultIDs(m.results)) != "[1]" {
				t.Fatalf("after the waited snapshot: sequence %d results %v", m.sequence, resultIDs(m.results))
			}
			m, snapshots := cursorPolls(t, h, m, 2)
			if m.sequence != 2 || fmt.Sprint(resultIDs(m.results)) != "[1]" || snapshots != 0 {
				t.Fatalf("after the polls: sequence %d results %v, %d snapshots", m.sequence, resultIDs(m.results), snapshots)
			}
		})
	}
}

// Review 10 finding P2 2, the reviewer's TestDroppedRecovery, as on main: a
// recovery snapshot waiting behind the list opening Connections, dropped
// unsent at a second loss, is asked for by the next answered poll although
// the discarded list's answer already showed the host reached. The list's
// rows are never applied, and one recovery snapshot settles the lost
// acknowledgement.
func TestARecoverySnapshotDroppedUnsentIsAskedForAgain(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m = heldOpenedList(t, m)
	held := h.answer(t, m)
	held.value.Connections = []store.Connection{row("cn_a", "ae_1", "revoked", "revoked")}
	m = lostAck(t, m, "cn_a")
	if m = update(t, m, emptyPoll()); !m.reads.wanted[readSnapshot] || m.reads.inFlightKind != readList {
		t.Fatalf("setup: the recovery snapshot is not waiting behind the list (reads %+v)", m.reads)
	}
	if m = update(t, m, refused); m.reads.wanted[readSnapshot] || !m.reads.owed {
		t.Fatalf("setup: the second loss did not drop the recovery snapshot unsent (reads %+v)", m.reads)
	}
	if m = update(t, m, held); !m.connected || m.connections[0].Status == "revoked" {
		t.Fatalf("the discarded list: connected %t rows %+v", m.connected, m.connections)
	}
	m, snapshots := cursorPolls(t, h, m, 4)
	if snapshots != 1 || m.detachedMutation != "" || m.connections[0].Status != "active" {
		t.Fatalf("after the polls: %d snapshots, detached %q rows %+v", snapshots, m.detachedMutation, m.connections)
	}
}

// Review 10 finding P2 4, the reviewer's TestHiddenRejection: a recovery
// snapshot that waited behind a list the loss discarded, which cleared the
// notice, shows its rejection, and keeps showing it through quiet polls.
func TestARejectedRecoverySnapshotThatWaitedShowsItsRejection(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m = heldOpenedList(t, m)
	m = update(t, m, refused)
	if m = update(t, m, emptyPoll()); !m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the reconnection asked for no snapshot (reads %+v)", m.reads)
	}
	if m = update(t, m, h.answer(t, m)); m.notice != "" || !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
		t.Fatalf("setup: the discarded list: notice %q (reads %+v)", m.notice, m.reads)
	}
	rejection := h.answer(t, m)
	rejection.err, rejection.value = &protocol.Rejection{Message: "database is locked"}, protocol.Response{}
	m = h.serve(t, update(t, m, rejection))
	if m.notice != "database is locked" || !strings.Contains(headerLine(m), " · connected") {
		t.Fatalf("the rejection: notice %q header %q", m.notice, headerLine(m))
	}
	for poll := range 3 {
		if m = quietPoll(t, h, m); m.notice != "database is locked" {
			t.Fatalf("poll %d: notice %q", poll+1, m.notice)
		}
	}
}

// Review 10 finding P3 1: a typed read dropped unsent at a loss names
// itself on the dropped row, beside the notice, which a change's lost
// acknowledgement still writes.
func TestADroppedTypedReadNamesItself(t *testing.T) {
	for _, loss := range []string{"Poll", "LostAcknowledgement"} {
		t.Run(loss, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			m := readsClientOn(t, h, "cn_a")
			m.surface = "Results"
			m, _ = m.snapshot()
			if m, _ = typeCommand(t, m, "/connection-grants cn_a"); !m.reads.wanted[readGrants] || !strings.Contains(headerLine(m), "read pending") {
				t.Fatalf("setup: the grant list is not waiting (reads %+v)", m.reads)
			}
			want := "Disconnected; waiting to reconnect"
			if loss == "Poll" {
				m = update(t, m, refused)
			} else {
				m = lostAck(t, m, "cn_a")
				want = "connection refused"
			}
			if dropped := "/connection-grants dropped: the host was lost; type it again"; m.reads.droppedRow(79) != dropped || !strings.Contains(m.View().Content, dropped) {
				t.Fatalf("after the loss: dropped row %q\n%s", m.reads.droppedRow(79), m.View().Content)
			}
			if m.reads.wanted[readGrants] || strings.Contains(headerLine(m), "read pending") || m.notice != want {
				t.Fatalf("after the loss: notice %q header %q (reads %+v)", m.notice, headerLine(m), m.reads)
			}
			if loss == "LostAcknowledgement" && m.detachedMutation == "" {
				t.Fatal("the lost acknowledgement left no warning")
			}
		})
	}
}
