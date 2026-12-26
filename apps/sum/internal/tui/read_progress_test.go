package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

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
// store changed after a results, board or routine answer it keeps, leaves
// the cursor where that answer was read. The next poll reports the change,
// and its ordinary snapshot shows it and settles the unknown
// acknowledgement the waited one left.
func TestAWaitedSnapshotNeverMovesTheCursorPastAChangeItDoesNotShow(t *testing.T) {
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
		before   string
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
			before: "[2 1]", after: "[3 2 1]",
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
			before: "[1]", after: "[1 2]",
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
			before: "active", after: "paused",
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
			if m.sequence != 2 || schedule.shown(m) != schedule.before || m.detachedMutation == "" {
				t.Fatalf("after the waited snapshot: sequence %d shown %q detached %q", m.sequence, schedule.shown(m), m.detachedMutation)
			}
			m, snapshots := cursorPolls(t, h, m, 4)
			if m.sequence != 3 || schedule.shown(m) != schedule.after || snapshots != 1 {
				t.Fatalf("after the polls: sequence %d shown %q, %d snapshots", m.sequence, schedule.shown(m), snapshots)
			}
			if m.detachedMutation != "" || !strings.Contains(m.notice, "authoritative host projection resynchronized") {
				t.Fatalf("the ordinary snapshot did not settle the acknowledgement: detached %q notice %q", m.detachedMutation, m.notice)
			}
		})
	}
}

// An answer to a request sent before a resynchronization numbered its
// sequence in the store the host replaced, so a snapshot that waited after
// it and keeps it leaves the cursor where the resynchronization put it.
func TestAWaitedSnapshotAfterAResynchronizationKeepsTheCursorBack(t *testing.T) {
	old, added := store.Result{ID: 7, Kind: "note"}, store.Result{ID: 1, Kind: "note"}
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	h.sequence = 5
	h.results = []store.Result{old}
	m := readsClientOn(t, h, "cn_a")
	m = heldOpenedList(t, m)
	held := h.answer(t, m)
	results := response{command: "list-results", known: m.known, value: protocol.Response{Results: []store.Result{old}}}
	h.sequence, h.results = 2, []store.Result{added}
	if m = update(t, m, pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}}); !m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the resynchronization asked for no snapshot (reads %+v)", m.reads)
	}
	m = update(t, m, results)
	m = h.serve(t, update(t, m, held))
	if m.sequence != 0 || fmt.Sprint(resultIDs(m.results)) != "[7]" {
		t.Fatalf("after the waited snapshot: sequence %d results %v", m.sequence, resultIDs(m.results))
	}
	m, _ = cursorPolls(t, h, m, 2)
	if m.sequence != 2 || fmt.Sprint(resultIDs(m.results)) != "[1]" {
		t.Fatalf("after the polls: sequence %d results %v", m.sequence, resultIDs(m.results))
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

// Review 10 finding P2 3, the reviewer's TestStarve: a background list is
// abandoned for an asked-for read at most once, and read again it goes in
// turn with the asked-for reads, so steady reads cannot keep an expired
// health off the screen past the idle interval and one more list. In the
// reviewer's cycle a grant list is typed before each list answer; in the
// other a grant list is always asked for again before the one in flight is
// answered. Once the health shows, the next idle list can be abandoned
// again.
func TestSteadyReadsCannotKeepTheIdleListAway(t *testing.T) {
	for _, schedule := range []string{"ReviewersCycle", "AnotherReadAlwaysAsked"} {
		t.Run(schedule, func(t *testing.T) {
			now := time.Unix(1_800_000_000, 0)
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			m := readsClient()
			m.width = 100
			m.clock = func() time.Time { return now }
			m.selectedConnectionID = "cn_a"
			m, _ = m.snapshot()
			m = h.serve(t, m)
			h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
			now = now.Add(idleRefreshInterval)
			if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readList || m.reads.inFlightOrigin != readBackground {
				t.Fatalf("setup: the idle poll read no list (reads %+v)", m.reads)
			}
			expired := func(m model) bool {
				return m.connections[0].HealthState == "expired" && !m.reads.rowsFailed && strings.Contains(m.View().Content, "expired")
			}
			if schedule == "ReviewersCycle" {
				for cycle := 1; cycle <= 2; cycle++ {
					list := h.answer(t, m)
					m, _ = typeCommand(t, m, "/connection-grants cn_a")
					m = update(t, m, list)
					if m.reads.inFlight && m.reads.inFlightKind == readGrants {
						m = update(t, m, h.answer(t, m))
					}
					m = update(t, m, emptyPoll())
					now = now.Add(time.Second)
					if cycle == 1 && expired(m) {
						t.Fatal("cycle 1: the abandoned list was applied")
					}
				}
			} else {
				// A grant list reads no rows, so only the list can show
				// the health.
				m, _ = m.wantRead(readGrants, "cn_a")
				for range 6 {
					m, _ = m.wantRead(readGrants, "cn_a")
					m = update(t, m, h.answer(t, m))
				}
			}
			if !expired(m) {
				t.Fatalf("health %q rows failed %t; the list read again did not apply (reads %+v)", m.connections[0].HealthState, m.reads.rowsFailed, m.reads)
			}
			m = h.serve(t, m)
			now = now.Add(idleRefreshInterval)
			if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readList || m.reads.inFlightOrigin != readBackground {
				t.Fatalf("the next idle poll read no list (reads %+v)", m.reads)
			}
			if m, _ = typeCommand(t, m, "/connection-grants cn_a"); !m.reads.inFlight || m.reads.inFlightKind != readGrants {
				t.Fatalf("the next idle list was not abandoned for the grant list (reads %+v)", m.reads)
			}
		})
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
// itself in the notice, unless the loss is a change's lost
// acknowledgement, whose failure stays the notice.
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
			want := "/connection-grants cn_a dropped: the host was lost; type it again"
			if loss == "Poll" {
				m = update(t, m, refused)
			} else {
				m = lostAck(t, m, "cn_a")
				want = "connection refused"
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
