package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// These tests follow the schedules of the eleventh independent review of the
// ordered reads, and neighbors of each, on the model alone, with readHost
// standing in for the host.

func routineView(id, state string) store.RoutineView {
	return store.RoutineView{Routine: store.Routine{RoutineID: id, State: state}}
}

func question(id, state string) store.ProviderQuestion {
	return store.ProviderQuestion{QuestionID: id, ConnectionID: "cn_a", ProviderRequestID: "pr_" + id, ProviderRequestVersion: 1, State: state}
}

// Review 11 finding P2 1, the reviewer's two-routine schedule and its
// neighbors, as on main: an answer that upserts one routine or provider
// question while a snapshot waits is applied on top of the snapshot's list,
// so the rest of that list is the snapshot's; an inspection of a result or a
// task writes no list at all. A list kept must be known to include the
// snapshot's sequence, so a list read before the poll that reported the
// change is replaced by the snapshot's, which shows the change at once.
func TestAnItemWriteKeepsTheRestOfAWaitedSnapshot(t *testing.T) {
	routines := func(m model) string {
		var out []string
		for _, view := range m.routines {
			out = append(out, view.Routine.RoutineID+"="+view.Routine.State)
		}
		return strings.Join(out, " ")
	}
	questions := func(m model) string {
		var out []string
		for _, question := range m.questions {
			out = append(out, question.QuestionID+"="+question.State)
		}
		return strings.Join(out, " ")
	}
	tasks := func(m model) string {
		if m.board == nil {
			return ""
		}
		var ids []int64
		for _, task := range m.board.Waiting {
			ids = append(ids, task.ID)
		}
		return fmt.Sprint(ids)
	}
	task := func(id int64) store.WorkTask {
		return store.WorkTask{ID: id, Title: "a task", Lifecycle: "waiting", Group: store.GroupWaiting}
	}
	inspect := func(view store.RoutineView, known int64) response {
		return response{command: "routine-inspect", known: known, value: protocol.Response{RoutineView: &view}}
	}
	for _, schedule := range []struct {
		name string
		// host is the host at sequence 1, before the client reads it, and
		// commit the change at sequence 2. early answers requests sent
		// before the poll that reports sequence 2, late those sent after
		// it; the client receives both while the snapshot waits.
		host        func(h *readHost)
		commit      func(h *readHost)
		early, late func(known int64) []response
		shown       func(m model) string
		// waited is what the waited snapshot leaves shown at waitedAt;
		// final is shown after four polls that took snapshots.
		waited    string
		waitedAt  int64
		final     string
		snapshots int
	}{
		{
			name: "ReviewersRoutines",
			commit: func(h *readHost) {
				h.routines = []store.RoutineView{routineView("rt_a", "active"), routineView("rt_b", "active")}
			},
			late: func(known int64) []response {
				return []response{inspect(routineView("rt_a", "active"), known)}
			},
			shown:  routines,
			waited: "rt_a=active rt_b=active", waitedAt: 2, final: "rt_a=active rt_b=active",
		},
		{
			name: "TwoOfThreeRoutinesInspected",
			commit: func(h *readHost) {
				h.routines = []store.RoutineView{routineView("rt_a", "active"), routineView("rt_b", "active"), routineView("rt_c", "active")}
			},
			late: func(known int64) []response {
				return []response{inspect(routineView("rt_b", "active"), known), inspect(routineView("rt_a", "active"), known)}
			},
			shown:  routines,
			waited: "rt_a=active rt_b=active rt_c=active", waitedAt: 2, final: "rt_a=active rt_b=active rt_c=active",
		},
		{
			// The inspection was read before the change, and the snapshot
			// after it, so the snapshot's routine is the newer: it is not
			// applied again, and the change shows at once.
			name: "RoutineInspectedBeforeThePoll",
			host: func(h *readHost) { h.routines = []store.RoutineView{routineView("rt_a", "active")} },
			commit: func(h *readHost) {
				h.routines = []store.RoutineView{routineView("rt_a", "paused"), routineView("rt_b", "active")}
			},
			early: func(known int64) []response {
				return []response{inspect(routineView("rt_a", "active"), known)}
			},
			shown:  routines,
			waited: "rt_a=paused rt_b=active", waitedAt: 2, final: "rt_a=paused rt_b=active",
		},
		{
			// A whole list read before the change and an item read after
			// it: the list is known to include only the sequence it was
			// read at, so the snapshot's replaces it, and the snapshot,
			// read after the item, already includes the item.
			name: "ListBeforeThePollThenItem",
			commit: func(h *readHost) {
				h.routines = []store.RoutineView{routineView("rt_a", "active"), routineView("rt_b", "active")}
			},
			early: func(known int64) []response {
				return []response{{command: "routine-list", known: known, value: protocol.Response{RoutineViews: []store.RoutineView{}}}}
			},
			late: func(known int64) []response {
				return []response{inspect(routineView("rt_a", "active"), known)}
			},
			shown:  routines,
			waited: "rt_a=active rt_b=active", waitedAt: 2, final: "rt_a=active rt_b=active",
		},
		{
			name: "ProviderQuestion",
			commit: func(h *readHost) {
				h.questions = []store.ProviderQuestion{question("pq_1", "pending"), question("pq_2", "pending")}
			},
			late: func(known int64) []response {
				settled := question("pq_1", "answered")
				return []response{{command: "settle-provider-question", known: known, value: protocol.Response{ProviderQuestion: &settled}}}
			},
			shown:  questions,
			waited: "pq_1=answered pq_2=pending", waitedAt: 2, final: "pq_1=answered pq_2=pending",
		},
		{
			name:   "InspectedResult",
			host:   func(h *readHost) { h.results = []store.Result{waitSummary} },
			commit: func(h *readHost) { h.results = []store.Result{waitNote, waitSummary} },
			late: func(known int64) []response {
				return []response{{command: "inspect-result", known: known, value: protocol.Response{ResultInspection: &protocol.ResultInspection{Result: waitNote}}}}
			},
			shown:  func(m model) string { return fmt.Sprint(resultIDs(m.results)) },
			waited: "[2 1]", waitedAt: 2, final: "[2 1]",
		},
		{
			name:   "InspectedTask",
			host:   func(h *readHost) { h.board = &store.Board{Waiting: []store.WorkTask{task(1)}} },
			commit: func(h *readHost) { h.board = &store.Board{Waiting: []store.WorkTask{task(1), task(2)}} },
			late: func(known int64) []response {
				inspected := task(1)
				return []response{{command: "inspect-task", known: known, value: protocol.Response{Task: &inspected}}}
			},
			shown:  tasks,
			waited: "[1 2]", waitedAt: 2, final: "[1 2]",
		},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			if schedule.host != nil {
				schedule.host(h)
			}
			m := readsClientOn(t, h, "cn_a")
			var early []response
			if schedule.early != nil {
				early = schedule.early(m.known)
			}
			m = heldOpenedList(t, m)
			held := h.answer(t, m)
			h.sequence = 2
			schedule.commit(h)
			if m = update(t, m, h.poll(m)); m.reads.inFlightKind != readList || !m.reads.wanted[readSnapshot] {
				t.Fatalf("setup: the snapshot is not waiting behind the list (reads %+v)", m.reads)
			}
			for _, answer := range early {
				m = update(t, m, answer)
			}
			if schedule.late != nil {
				for _, answer := range schedule.late(m.known) {
					m = update(t, m, answer)
				}
			}
			m = h.serve(t, update(t, m, held))
			settled(t, m)
			if m.sequence != schedule.waitedAt || schedule.shown(m) != schedule.waited {
				t.Fatalf("after the waited snapshot: sequence %d shown %q, want %d %q", m.sequence, schedule.shown(m), schedule.waitedAt, schedule.waited)
			}
			m, snapshots := cursorPolls(t, h, m, 4)
			if m.sequence != 2 || schedule.shown(m) != schedule.final || snapshots != schedule.snapshots {
				t.Fatalf("after the polls: sequence %d shown %q, %d snapshots; want 2 %q, %d", m.sequence, schedule.shown(m), snapshots, schedule.final, schedule.snapshots)
			}
		})
	}
}

// Review 11 finding P2 2, the reviewer's DroppedRecovery with SettledView,
// and the same with a focused task group and with a notice, as on main: a
// recovery snapshot a second loss dropped unsent and the next poll asks for
// again keeps what was written since the poll first asked for it, as main's
// snapshot, sent at that first ask, would have been answered before it. In
// ViewBeforeTheSecondLoss the view is opened while the snapshot still
// waits. In FocusThenRefusedList the summaries view opens before the
// focus, and a Results list fails after it over the view's rows, which
// owes a snapshot already owed: the
// one snapshot still keeps what was written since the first ask (review 19
// finding P2 2's neighbor). A recovery snapshot asked for again that the
// host rejects is not sent again on quiet polls.
func TestARecoverySnapshotAskedForAgainKeepsWhatWasWrittenSinceTheFirstAsk(t *testing.T) {
	want := "database is locked"
	for _, schedule := range []string{"View", "ViewBeforeTheSecondLoss", "Focus", "FocusThenRefusedList", "Notice", "Rejected"} {
		t.Run(schedule, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			h.results = []store.Result{waitSummary, waitNote}
			h.board = &store.Board{Waiting: []store.WorkTask{waitTask}}
			m := readsClientOn(t, h, "cn_a")
			m.width = 100
			m = heldOpenedList(t, m)
			held := h.answer(t, m)
			m = lostAck(t, m, "cn_a")
			if m = update(t, m, emptyPoll()); !m.reads.wanted[readSnapshot] || m.reads.inFlightKind != readList {
				t.Fatalf("setup: the recovery snapshot is not waiting behind the list (reads %+v)", m.reads)
			}
			if schedule == "ViewBeforeTheSecondLoss" {
				m = openSummaries(t, m)
			}
			if m = update(t, m, refused); m.reads.wanted[readSnapshot] || !m.reads.owed {
				t.Fatalf("setup: the second loss did not drop the recovery snapshot unsent (reads %+v)", m.reads)
			}
			if m = update(t, m, held); !m.connected {
				t.Fatal("setup: the discarded list did not show the host reached")
			}
			switch schedule {
			case "View":
				m = openSummaries(t, m)
			case "Focus", "FocusThenRefusedList":
				if schedule == "FocusThenRefusedList" {
					m = openSummaries(t, m)
				}
				m, _ = m.gotoSurface("Tasks")
				m = update(t, m, response{command: "board", known: m.known, value: protocol.Response{Board: h.board}})
				if m = update(t, m, letter("l")); m.taskGroup != store.GroupBacklog {
					t.Fatalf("setup: l focused %q", m.taskGroup)
				}
				if schedule == "FocusThenRefusedList" {
					opened, _ := m.gotoSurface("Results")
					if m = update(t, opened, answering(opened, response{command: "list-results", interactive: true, err: &protocol.Rejection{Message: want}})); !m.choice.stale || !m.reads.owed {
						t.Fatalf("setup: the refused list left stale %t owed %t", m.choice.stale, m.reads.owed)
					}
				}
			case "Notice":
				m = update(t, m, response{command: "list-results", interactive: true, err: &protocol.Rejection{Message: want}})
			case "Rejected":
				h.fail["snapshot"] = &protocol.Rejection{Message: want}
			}
			if schedule == "Rejected" {
				m = update(t, m, emptyPoll())
				if !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
					t.Fatalf("the poll did not ask for the owed snapshot again (reads %+v)", m.reads)
				}
				m = h.serve(t, m)
				for poll := range 3 {
					if m = quietPoll(t, h, m); m.notice != want {
						t.Fatalf("poll %d: notice %q", poll+1, m.notice)
					}
				}
				return
			}
			if strings.HasPrefix(schedule, "View") {
				m.surface = "Results"
			}
			m, snapshots := cursorPolls(t, h, m, 4)
			if snapshots != 1 || m.detachedMutation != "" {
				t.Fatalf("after the polls: %d snapshots, detached %q", snapshots, m.detachedMutation)
			}
			switch schedule {
			case "View", "ViewBeforeTheSecondLoss":
				if !slices.Equal(resultIDs(m.results), []int64{1}) || strings.Contains(m.View().Content, waitNote.Content) {
					t.Fatalf("the recovery snapshot replaced the view's results: %v", resultIDs(m.results))
				}
			case "Focus", "FocusThenRefusedList":
				if m.taskGroup != store.GroupBacklog {
					t.Fatalf("the recovery snapshot moved the focused group to %q", m.taskGroup)
				}
			case "Notice":
				if m.notice != want {
					t.Fatalf("the recovery snapshot replaced the notice with %q", m.notice)
				}
			}
		})
	}
}

// clockedClient is a client on a clock the test moves, focused on cn_a,
// that has applied the host's snapshot.
func clockedClient(t *testing.T, h *readHost, now *time.Time) model {
	t.Helper()
	m := readsClient()
	m.width = 100
	m.clock = func() time.Time { return *now }
	m.selectedConnectionID = "cn_a"
	m, _ = m.snapshot()
	return h.serve(t, m)
}

// Review 11 finding P2 3, both of the reviewer's schedules and review 10's
// TestStarve, as on main where every read is sent when asked: a background
// read wanted for idleRefreshInterval takes the next turn ahead of any read
// asked for and not yet sent, and once sent it is not abandoned. An idle
// list refreshes rows read idleRefreshInterval ago, so it is overdue as soon
// as it is wanted. So under steady typing an expired health shows after the
// read in flight at the idle poll and the list, and a revoked grant or an
// expired custody within the interval of the update that made its read
// wanted, plus the read in flight, any other overdue read wanted no later,
// and its own.
func TestAnOverdueBackgroundReadTakesTheNextTurn(t *testing.T) {
	interval := int(idleRefreshInterval / time.Second)
	for _, schedule := range []struct {
		name string
		// within is the last cycle, one per simulated second, by which
		// the change shows.
		within int
	}{
		{"ReviewersStarve", 1},
		{"GrantsQueuedBeforeTheIdlePoll", 2},
		// The inspection, wanted with the grant list by the same snapshot,
		// is overdue with it and goes first.
		{"ListsQueuedWhileTheGrantListIsWanted", interval + 3},
		{"ListsQueuedWhileTheInspectionIsWanted", interval + 2},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			now := time.Unix(1_800_000_000, 0)
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
			grant := store.ConnectionGrant{GrantID: "cg_1", ConnectionID: "cn_a", AccountEpoch: "ae_1", ActionID: "notion.search", GrantKind: "standing"}
			h.grants["cn_a"] = []store.ConnectionGrant{grant}
			h.custody["cn_a"] = "ready"
			m := clockedClient(t, h, &now)
			var cycle func() model
			var shown func(m model) bool
			switch schedule.name {
			case "ReviewersStarve":
				h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
				now = now.Add(idleRefreshInterval)
				if m = update(t, m, emptyPoll()); !m.reads.inFlight || m.reads.inFlightKind != readList || m.reads.inFlightOrigin != readBackground {
					t.Fatalf("setup: the idle poll read no list (reads %+v)", m.reads)
				}
				cycle = func() model {
					list := h.answer(t, m)
					m, _ = typeCommand(t, m, "/connection-grants cn_a")
					m = update(t, m, list)
					if m.reads.inFlight && m.reads.inFlightKind == readGrants {
						m = update(t, m, h.answer(t, m))
					}
					return update(t, m, emptyPoll())
				}
			case "GrantsQueuedBeforeTheIdlePoll":
				h.connections = []store.Connection{row("cn_a", "ae_1", "active", "expired")}
				now = now.Add(idleRefreshInterval - time.Second)
				m, _ = typeCommand(t, m, "/connection-grants cn_a")
				now = now.Add(time.Second)
				if m = update(t, m, emptyPoll()); !m.reads.wanted[readList] || m.reads.inFlightKind != readGrants {
					t.Fatalf("setup: the idle list is not waiting behind the grant list (reads %+v)", m.reads)
				}
				cycle = func() model {
					m, _ = typeCommand(t, m, "/connection-grants cn_a")
					m = update(t, m, h.answer(t, m))
					return update(t, m, emptyPoll())
				}
			default:
				inspection := schedule.name == "ListsQueuedWhileTheInspectionIsWanted"
				if m = h.serve(t, update(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})); grantLine(m, grant) == "" || !strings.Contains(custodyLine(m), "ready") {
					t.Fatalf("setup: Enter did not show the grant and custody:\n%s", m.View().Content)
				}
				revoked := grant
				revoked.RevokedAt = 1
				h.grants["cn_a"], h.custody["cn_a"] = []store.ConnectionGrant{revoked}, "expired"
				h.sequence = 2
				m = update(t, m, h.poll(m))
				m, _ = typeCommand(t, m, "/connections")
				if m = update(t, m, h.answer(t, m)); !m.reads.wanted[readGrants] || m.reads.origin[readGrants] != readBackground || m.reads.inFlightKind != readList {
					t.Fatalf("setup: the grant list is not wanted behind the typed list (reads %+v)", m.reads)
				}
				cycle = func() model {
					m, _ = typeCommand(t, m, "/connections")
					m = update(t, m, h.answer(t, m))
					return update(t, m, emptyPoll())
				}
				shown = func(m model) bool { return strings.Contains(grantLine(m, grant), "revoked") }
				if inspection {
					shown = func(m model) bool { return m.credentialStates["cn_a"] == "expired" }
				}
			}
			if shown == nil {
				shown = func(m model) bool {
					return m.connections[0].HealthState == "expired" && !m.reads.rowsFailed && strings.Contains(m.View().Content, "expired")
				}
			}
			first := 0
			for at := 1; at <= 3*interval && first == 0; at++ {
				m = cycle()
				now = now.Add(time.Second)
				if shown(m) {
					first = at
				}
			}
			if first == 0 || first > schedule.within {
				t.Fatalf("the change showed at cycle %d, not by cycle %d (reads %+v)", first, schedule.within, m.reads)
			}
		})
	}
}

// Neighbors of finding P2 3. An overdue read goes ahead of asked-for reads
// without taking their turn, so with two overdue background reads and a
// snapshot and a grant list asked for, the snapshot, whose turn comes first
// after the last grant list sent, is the third read sent. And a failed
// overdue list, wanted again for the failed rows, is not overdue again for
// an interval: a grant list asked for meanwhile goes first.
func TestAnOverdueReadNeverTakesTheTurnOfAnAskedRead(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := clockedClient(t, h, &now)
	m.reads.inspectTarget, m.reads.grantTarget, m.reads.last = "cn_a", "cn_a", readGrants
	m.reads.ask(readList, readBackground, now.Add(-idleRefreshInterval))
	m.reads.ask(readInspection, readBackground, now.Add(-idleRefreshInterval))
	m.reads.ask(readSnapshot, readAsked, now)
	m.reads.ask(readGrants, readTyped, now)
	m, _ = m.sendRead()
	var order []string
	for range 4 {
		order = append(order, readCommands[m.reads.inFlightKind])
		m = update(t, m, h.answer(t, m))
	}
	if want := []string{"list-connections", "inspect-connection", "snapshot", "list-connection-grants"}; !slices.Equal(order, want) {
		t.Fatalf("reads sent in the order %v, not %v", order, want)
	}

	t.Run("AFailedOverdueListWaitsAnotherInterval", func(t *testing.T) {
		now := time.Unix(1_800_000_000, 0)
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := clockedClient(t, h, &now)
		now = now.Add(idleRefreshInterval)
		h.fail["list-connections"] = &protocol.Rejection{Message: "database is locked"}
		m = h.serve(t, update(t, m, emptyPoll()))
		if !m.reads.rowsFailed {
			t.Fatal("setup: the idle list did not fail")
		}
		m, _ = typeCommand(t, m, "/connection-grants cn_a")
		now = now.Add(time.Second)
		m = update(t, m, emptyPoll())
		m, _ = typeCommand(t, m, "/connection-grants cn_a")
		if m = update(t, m, h.answer(t, m)); m.reads.inFlightKind != readGrants || !m.reads.wanted[readList] {
			t.Fatalf("the failed list went ahead of the grant list asked for (reads %+v)", m.reads)
		}
	})
}

// Review 11 finding P2 4, both of the reviewer's schedules and two
// neighbors: a typed read dropped unsent at a loss is named on the dropped
// row, one row for every typed read dropped, short enough for 80 columns
// whatever the connection's ID, beside whatever notice the answers wrote. No
// answer to a request sent before the loss, the discarded snapshot's or a
// board's, removes it, nor does the reconnection's snapshot that waited
// behind the discarded one, which the client asked for itself. The answer
// to a request the operator sent after the loss, here the list typed again,
// removes it. A typed grant list whose connection a later list lacks is
// still sent, and its answer, here a refusal, applies as any answer does.
func TestEveryDroppedTypedReadIsNamed(t *testing.T) {
	one := "/connection-grants dropped: the host was lost; type it again"
	both := "/connections and /connection-grants dropped: the host was lost; type them again"
	transport := errors.New("connection refused")
	for _, schedule := range []struct{ name, want, notice string }{
		{"WaitedSnapshotLost", one, "connection refused"},
		{"BothQueuedBehindASnapshot", both, "Disconnected; waiting to reconnect"},
		{"DiscardedSnapshotLost", one, "connection refused"},
		{"DiscardedSnapshotAnsweredAfterTheLoss", both, "Disconnected; waiting to reconnect"},
		{"BoardSentBeforeTheLossAnsweredAfterIt", both, ""},
	} {
		t.Run(schedule.name, func(t *testing.T) {
			h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row(fullID, "ae_1", "active", "ready"))
			m := readsClientOn(t, h, "cn_a")
			m.width = 80
			m = heldOpenedList(t, m)
			held := h.answer(t, m)
			m = advanceAndPoll(t, h, m)
			if m = update(t, m, held); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
				t.Fatalf("setup: the waited snapshot was not sent (reads %+v)", m.reads)
			}
			switch schedule.name {
			case "WaitedSnapshotLost":
				m, _ = typeCommand(t, m, "/connection-grants "+fullID)
				lost := h.answer(t, m)
				lost.err, lost.value = transport, protocol.Response{}
				m = update(t, m, lost)
			case "BothQueuedBehindASnapshot":
				m, _ = typeCommand(t, m, "/connections")
				m, _ = typeCommand(t, m, "/connection-grants "+fullID)
				m = update(t, m, refused)
			case "DiscardedSnapshotLost":
				discarded := h.answer(t, m)
				discarded.err, discarded.value = transport, protocol.Response{}
				m = update(t, m, refused)
				if m = update(t, m, emptyPoll()); !m.reads.wanted[readSnapshot] || !m.reads.discard {
					t.Fatalf("setup: the recovery snapshot is not waiting behind the discarded one (reads %+v)", m.reads)
				}
				m, _ = typeCommand(t, m, "/connection-grants "+fullID)
				m = update(t, m, discarded)
			case "DiscardedSnapshotAnsweredAfterTheLoss":
				late := h.answer(t, m)
				m, _ = typeCommand(t, m, "/connections")
				m, _ = typeCommand(t, m, "/connection-grants "+fullID)
				m = update(t, m, refused)
				m = update(t, m, late)
			case "BoardSentBeforeTheLossAnsweredAfterIt":
				board := response{command: "board", value: protocol.Response{Board: &store.Board{}}, losses: m.reads.losses}
				m, _ = typeCommand(t, m, "/connections")
				m, _ = typeCommand(t, m, "/connection-grants "+fullID)
				m = update(t, m, refused)
				m = update(t, m, board)
			}
			if m.notice != schedule.notice || m.reads.droppedRow(79) != schedule.want || !strings.Contains(m.View().Content, schedule.want) {
				t.Fatalf("after the loss: notice %q, dropped row %q\n%s", m.notice, m.reads.droppedRow(79), m.View().Content)
			}
			if m.reads.typedPending() || strings.Contains(headerLine(m), "read pending") {
				t.Fatalf("a dropped read is still pending (reads %+v)", m.reads)
			}
			if schedule.name == "BothQueuedBehindASnapshot" {
				if m = update(t, m, emptyPoll()); !m.reads.wanted[readSnapshot] {
					t.Fatalf("setup: the reconnection took no recovery snapshot (reads %+v)", m.reads)
				}
				if m = h.serve(t, m); m.reads.droppedRow(79) != schedule.want {
					t.Fatalf("an answer from before the loss, or the snapshot that waited behind it, removed the dropped row: %q", m.reads.droppedRow(79))
				}
				m, _ = typeCommand(t, m, "/connections")
				if m = h.serve(t, m); m.reads.droppedRow(79) != "" || strings.Contains(m.View().Content, "dropped") {
					t.Fatalf("the answer to the list typed again did not remove the dropped row: %q", m.reads.droppedRow(79))
				}
			}
		})
	}

	t.Run("SnapshotSentAtOnceAnsweredAfterTheLoss", func(t *testing.T) {
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"), row(fullID, "ae_1", "active", "ready"))
		m := readsClientOn(t, h, "cn_a")
		m.width = 80
		if m = advanceAndPoll(t, h, m); !m.reads.inFlight || m.reads.inFlightKind != readSnapshot {
			t.Fatalf("setup: the snapshot was not sent at once (reads %+v)", m.reads)
		}
		late := h.answer(t, m)
		m, _ = typeCommand(t, m, "/connections")
		m, _ = typeCommand(t, m, "/connection-grants "+fullID)
		m = update(t, m, refused)
		if m = update(t, m, late); m.reads.droppedRow(79) != both {
			t.Fatalf("the late answer removed the dropped row: %q", m.reads.droppedRow(79))
		}
	})

	t.Run("TypedGrantListOfAConnectionALaterListLacks", func(t *testing.T) {
		now := time.Unix(1_800_000_000, 0)
		h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
		m := clockedClient(t, h, &now)
		m, _ = typeCommand(t, m, "/connection-grants cn_a")
		mine := h.answer(t, m)
		m, _ = typeCommand(t, m, "/connection-grants cn_gone")
		now = now.Add(idleRefreshInterval)
		m = update(t, m, emptyPoll())
		if m = update(t, m, mine); m.reads.inFlightKind != readList || m.reads.inFlightOrigin != readBackground || !m.reads.wanted[readGrants] {
			t.Fatalf("setup: the idle list did not go before the typed grant list (reads %+v)", m.reads)
		}
		h.fail["list-connection-grants"] = &protocol.Rejection{Message: "connection not found"}
		if m = update(t, m, h.answer(t, m)); !m.reads.inFlight || m.reads.inFlightKind != readGrants || m.reads.inFlightConnection != "cn_gone" {
			t.Fatalf("the typed grant list was not sent (reads %+v)", m.reads)
		}
		if m = h.serve(t, m); m.notice != "connection not found" {
			t.Fatalf("the host's answer is not the notice: %q", m.notice)
		}
	})
}

// Review 16 limit P3 1: with the host offline, a failed poll and the
// operator opening Results, whose list cannot reach the host either,
// alternated 1,000 times with no read in flight or owed, keep at most the
// writes since the last failed poll, which nothing can keep anyway.
func TestTheWriteLogStaysBoundedWhileOffline(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	unreachable := response{command: "list-results", interactive: true, err: errors.New("connection refused")}
	most := 0
	for range 1000 {
		m = update(t, m, refused)
		m, _ = m.gotoSurface("Results")
		m = update(t, m, answering(m, unreachable))
		if m.reads.inFlight || m.reads.owed || slices.Contains(m.reads.wanted[:], true) {
			t.Fatalf("setup: a read is in flight, owed or wanted (reads %+v)", m.reads)
		}
		most = max(most, len(m.written.log))
	}
	if most > 2 {
		t.Fatalf("the write log grew to %d writes", most)
	}
}

// Review 17 limit P3 1: the same offline loop while a recovery snapshot is
// owed, which pins every write since it was first asked for. The
// reviewer's setup: hold the Connections list, lose an acknowledgement,
// answer a quiet poll, which owes the recovery snapshot behind the list,
// fail the next poll, which drops it unsent, and release the discarded
// list. The log keeps, of the notices written since, only the latest,
// which is all a snapshot sent later keeps.
func TestTheWriteLogStaysBoundedWhileARecoverySnapshotIsOwed(t *testing.T) {
	h := newReadHost(row("cn_a", "ae_1", "active", "ready"))
	m := readsClientOn(t, h, "cn_a")
	m, _ = m.gotoSurface("Connections")
	list := h.answer(t, m)
	m = update(t, m, response{command: "list-provider-questions"})
	m = update(t, m, response{command: "pause-connection", connectionID: "cn_a", mutation: true, interactive: true, err: errors.New("connection refused")})
	m = update(t, m, h.poll(m))
	if !m.reads.owed || !m.reads.wanted[readSnapshot] {
		t.Fatalf("setup: the recovery snapshot is not owed behind the list (reads %+v)", m.reads)
	}
	m = update(t, update(t, m, refused), list)
	if !m.reads.owed || m.reads.inFlight || slices.Contains(m.reads.wanted[:], true) {
		t.Fatalf("setup: the recovery snapshot is not owed unsent with nothing in flight (reads %+v)", m.reads)
	}
	unreachable := response{command: "list-results", interactive: true, err: errors.New("connection refused")}
	most := 0
	for range 1000 {
		m = update(t, m, refused)
		m, _ = m.gotoSurface("Results")
		m = update(t, m, answering(m, unreachable))
		if !m.reads.owed || m.reads.inFlight {
			t.Fatalf("setup: the recovery snapshot is no longer owed, or a read is in flight (reads %+v)", m.reads)
		}
		most = max(most, len(m.written.log))
	}
	if most > 2 {
		t.Fatalf("the write log grew to %d writes", most)
	}
}
