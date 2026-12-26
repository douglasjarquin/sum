package tui

import (
	"cmp"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// storeHost stands in for a host whose store changes: results, tasks and
// routines are created, updated, paused and deleted, each change one
// sequence. It answers a request when the test delivers its answer, from
// what it holds then, or, for a connection read the test chose to read at
// once, from what it held when the read was sent.
type storeHost struct {
	sequence int64
	next     int64
	results  []store.Result
	tasks    []store.WorkTask
	routines []store.RoutineView
	rows     []store.Connection
}

func (h *storeHost) board() *store.Board {
	board := &store.Board{}
	for _, task := range h.tasks {
		switch task.Group {
		case store.GroupWaiting:
			board.Waiting = append(board.Waiting, task)
		case store.GroupBacklog:
			board.Backlog = append(board.Backlog, task)
		default:
			board.Done = append(board.Done, task)
		}
	}
	return board
}

func (h *storeHost) summaries() []store.Result {
	return slices.DeleteFunc(slices.Clone(h.results), func(result store.Result) bool { return result.Kind != "summary" })
}

// answer is the host's answer, from what it holds now, to req, a request
// about subject: a routine, result or task ID.
func (h *storeHost) answer(req response, subject string) response {
	req.err, req.value = nil, protocol.Response{}
	switch req.command {
	case "snapshot":
		req.value.Snapshot = &store.Snapshot{Sequence: h.sequence, Connections: slices.Clone(h.rows), Results: slices.Clone(h.results), Board: h.board(), Routines: slices.Clone(h.routines)}
	case "list-connections":
		req.value.Connections = slices.Clone(h.rows)
	case "inspect-connection":
		row := h.rows[0]
		req.value.Connection, req.value.CredentialState = &row, "ready"
	case "list-results":
		req.value.Results = slices.Clone(h.results)
	case "open-view":
		req.value.View, req.value.Results = &store.View{Name: "summaries", KindFilter: "summary"}, h.summaries()
	case "board":
		req.value.Board = h.board()
	case "routine-list":
		req.value.RoutineViews = slices.Clone(h.routines)
	case "routine-inspect":
		index := slices.IndexFunc(h.routines, func(view store.RoutineView) bool { return view.Routine.RoutineID == subject })
		if index < 0 {
			req.err = &protocol.Rejection{Message: "routine not found"}
			break
		}
		view := h.routines[index]
		req.value.RoutineView = &view
	case "inspect-result":
		if index := slices.IndexFunc(h.results, func(result store.Result) bool { return fmt.Sprint(result.ID) == subject }); index >= 0 {
			req.value.ResultInspection = &protocol.ResultInspection{Result: h.results[index]}
		}
	case "inspect-task":
		if index := slices.IndexFunc(h.tasks, func(task store.WorkTask) bool { return fmt.Sprint(task.ID) == subject }); index >= 0 {
			task := h.tasks[index]
			req.value.Task = &task
		}
	}
	return req
}

// change makes one store change, chosen by rng, at the next sequence.
func (h *storeHost) change(rng *rand.Rand) string {
	h.sequence++
	h.next++
	id := h.next
	groups := []string{store.GroupWaiting, store.GroupBacklog, store.GroupDone}
	switch rng.IntN(9) {
	case 0:
		h.results = append([]store.Result{{ID: id, Kind: []string{"summary", "note"}[rng.IntN(2)], Content: fmt.Sprint("result ", id)}}, h.results...)
		return "a result created"
	case 1:
		if len(h.results) > 0 {
			i := rng.IntN(len(h.results))
			h.results = slices.Clone(h.results)
			h.results[i].Content = fmt.Sprint("updated ", id)
			return "a result updated"
		}
	case 2:
		if len(h.results) > 0 {
			h.results = slices.Delete(slices.Clone(h.results), 0, 1)
			return "a result deleted"
		}
	case 3:
		h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: id, Title: fmt.Sprint("task ", id), Lifecycle: "open", Group: groups[rng.IntN(2)]})
		return "a task created"
	case 4:
		if len(h.tasks) > 0 {
			i := rng.IntN(len(h.tasks))
			h.tasks = slices.Clone(h.tasks)
			h.tasks[i].Group = groups[rng.IntN(len(groups))]
			return "a task moved"
		}
	case 5:
		if len(h.tasks) > 0 {
			i := rng.IntN(len(h.tasks))
			h.tasks = slices.Delete(slices.Clone(h.tasks), i, i+1)
			return "a task deleted"
		}
	case 6:
		h.routines = append(slices.Clone(h.routines), routineView(fmt.Sprint("rt_", id), "active"))
		return "a routine created"
	case 7:
		if len(h.routines) > 0 {
			i := rng.IntN(len(h.routines))
			h.routines = slices.Clone(h.routines)
			h.routines[i].Routine.State = map[string]string{"active": "paused", "paused": "active"}[h.routines[i].Routine.State]
			return "a routine paused or resumed"
		}
	case 8:
		if len(h.routines) > 0 {
			i := rng.IntN(len(h.routines))
			h.routines = slices.Delete(slices.Clone(h.routines), i, i+1)
			return "a routine deleted"
		}
	}
	h.sequence--
	return "no change"
}

func (h *storeHost) poll(m model) pollResponse {
	if m.sequence > h.sequence {
		return pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}}
	}
	items := []store.Update{}
	for sequence := m.sequence + 1; sequence <= h.sequence; sequence++ {
		items = append(items, store.Update{Sequence: sequence, Kind: "results"})
	}
	return pollResponse{updates: &store.Updates{Items: items}}
}

// held is a request the client sent and the host has not answered: about
// is its subject, and read, if set, the answer the host read when it was
// sent.
type held struct {
	req   response
	about string
	read  *response
}

// sentBy runs cmd's host requests, never the poll tick, against the test
// client's empty socket, and returns each as sent.
func sentBy(cmd tea.Cmd) []response {
	if cmd == nil || isPollTick(cmd) {
		return nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var out []response
		for _, each := range msg {
			out = append(out, sentBy(each)...)
		}
		return out
	case response:
		return []response{msg}
	}
	return nil
}

// projection is what m shows of the store, in a stable order, and the same
// read from the host's snapshot. Results show either the whole list or,
// with a view open, the view's rows.
func projection(m model) string {
	return fmt.Sprintf("results %v\ntasks %v\nroutines %v\nconnections %v", sortedResults(m.results), sortedTasks(m.board), sortedRoutines(m.routines), m.connections)
}

func sortedResults(results []store.Result) []string {
	var out []string
	for _, result := range results {
		out = append(out, fmt.Sprintf("%d:%s:%s", result.ID, result.Kind, result.Content))
	}
	slices.Sort(out)
	return out
}

func sortedTasks(board *store.Board) []string {
	var out []string
	for _, task := range allBoardTasks(board) {
		out = append(out, fmt.Sprintf("%d:%s", task.ID, task.Group))
	}
	slices.Sort(out)
	return out
}

func sortedRoutines(routines []store.RoutineView) []string {
	sorted := slices.SortedFunc(slices.Values(routines), func(a, b store.RoutineView) int { return cmp.Compare(a.Routine.RoutineID, b.Routine.RoutineID) })
	var out []string
	for _, view := range sorted {
		out = append(out, view.Routine.RoutineID+"="+view.Routine.State)
	}
	return out
}

// settleSeeds is how many schedules TestTheCursorNeverPassesAChangeNotShown
// runs.
const settleSeeds = 120

// The cursor property: the update position never advances past a store
// change whose effect is not on screen. Over seeded schedules of store
// changes, the operator's surface reads, typed routine inspections, result
// and task inspections, saved views, refreshes and typed connection lists,
// polls that succeed or fail, and every answer held and released in any
// order, some rejected or unable to reach the host, once everything is
// answered and four polls from the client's own cursor have taken what
// snapshots they ask for, the client shows exactly what a snapshot of the
// host shows at the same sequence: the same tasks, routines and connection
// rows, and the same results, or the open view's rows of them. Selections
// are the operator's, so they are not compared.
//
// The host reads each answer other than a connection read when it is
// delivered: an answer read earlier and delivered after a later snapshot
// applies over it on main too, since only connection reads are ordered.
func TestTheCursorNeverPassesAChangeNotShown(t *testing.T) {
	rejected := &protocol.Rejection{Message: "database is locked"}
	transport := errors.New("connection refused")
	var waited, holds, losses int
	for seed := range uint64(settleSeeds) {
		rng := rand.New(rand.NewPCG(seed, 12))
		now := time.Unix(1_800_000_000, 0)
		h := &storeHost{sequence: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, routines: []store.RoutineView{routineView("rt_0", "active")}}
		m := readsClient()
		m.socket, m.width = "", 100
		m.clock = func() time.Time { return now }
		m.selectedConnectionID = "cn_a"
		var pending []held
		var token uint64
		var log []string
		// step delivers msg, or runs do, and holds every request the client
		// sends in reply; a connection read is read at once or on delivery.
		step := func(name string, do func() (model, tea.Cmd), about string) {
			log = append(log, name)
			before := m.reads.token
			var cmd tea.Cmd
			m, cmd = do()
			for _, req := range sentBy(cmd) {
				pending = append(pending, held{req: req, about: about})
			}
			if m.reads.token != before && m.reads.token != token {
				token = m.reads.token
				for i := range pending {
					if pending[i].req.readToken == token && rng.IntN(2) == 0 {
						read := h.answer(pending[i].req, "")
						pending[i].read = &read
					}
				}
			}
		}
		deliver := func(msg tea.Msg) func() (model, tea.Cmd) {
			return func() (model, tea.Cmd) {
				next, cmd := m.Update(msg)
				return next.(model), cmd
			}
		}
		release := func(i int, outcome error) {
			p := pending[i]
			pending = slices.Delete(pending, i, i+1)
			answer := h.answer(p.req, p.about)
			if p.read != nil {
				answer = *p.read
			}
			if outcome != nil {
				answer.err, answer.value = outcome, protocol.Response{}
			}
			if p.req.readToken == m.reads.token && m.reads.inFlight {
				if m.reads.inFlightAsked < m.reads.inFlightSent {
					waited++
				}
			}
			if answer.err != nil && rejectionOf(answer.err) == nil {
				losses++
			}
			step("the answer to "+p.req.command, deliver(answer), "")
			if snapshot := answer.value.Snapshot; snapshot != nil && m.sequence < snapshot.Sequence && m.sequence >= 0 && p.req.readToken != 0 {
				holds++
			}
		}
		step("start", m.snapshot, "")
		for range 70 {
			switch event := rng.IntN(20); {
			case event < 5:
				log = append(log, h.change(rng))
			case event < 7:
				surface := []string{"Results", "Tasks", "Routines", "Connections", "Thread"}[rng.IntN(5)]
				step("open "+surface, func() (model, tea.Cmd) { return m.gotoSurface(surface) }, "")
			case event == 7:
				step("open the summaries view", func() (model, tea.Cmd) { return typeCommand(t, m, "/view-open summaries") }, "")
			case event == 8:
				id := fmt.Sprint("rt_", rng.Int64N(h.next+1))
				if len(h.routines) > 0 && rng.IntN(3) > 0 {
					id = h.routines[rng.IntN(len(h.routines))].Routine.RoutineID
				}
				step("inspect "+id, func() (model, tea.Cmd) { return typeCommand(t, m, "/routine-inspect "+id) }, id)
			case event == 9:
				if len(m.results) > 0 {
					m.selectedResultID = m.results[rng.IntN(len(m.results))].ID
					step("inspect a result", m.inspectSelectedResult, fmt.Sprint(m.selectedResultID))
				}
			case event == 10:
				if tasks := allBoardTasks(m.board); len(tasks) > 0 {
					m.selectedTaskID = tasks[rng.IntN(len(tasks))].ID
					step("inspect a task", m.inspectSelectedTask, fmt.Sprint(m.selectedTaskID))
				}
			case event == 11:
				step("refresh", deliver(ctrlKey('r')), "")
			case event == 12:
				step("type /connections", func() (model, tea.Cmd) { return typeCommand(t, m, "/connections") }, "")
			case event < 15:
				if rng.IntN(5) == 0 {
					step("a failed poll", deliver(refused), "")
				} else {
					step("an answered poll", deliver(h.poll(m)), "")
				}
			default:
				if len(pending) > 0 {
					outcome := []error{nil, nil, nil, nil, nil, nil, nil, nil, rejected, transport}[rng.IntN(10)]
					release(rng.IntN(len(pending)), outcome)
				}
			}
			if rng.IntN(8) == 0 {
				now = now.Add(idleRefreshInterval)
			}
		}
		for len(pending) > 0 {
			release(rng.IntN(len(pending)), nil)
		}
		for range 4 {
			step("a cursor poll", deliver(h.poll(m)), "")
			for len(pending) > 0 {
				release(0, nil)
			}
		}
		if m.reads.inFlight || slices.Contains(m.reads.wanted[:], true) {
			t.Fatalf("seed %d: reads outstanding after settling (reads %+v)\n%s", seed, m.reads, strings.Join(log, "\n"))
		}
		want := h.answer(response{command: "snapshot"}, "").value.Snapshot
		host := model{results: want.Results, board: want.Board, routines: want.Routines, connections: want.Connections}
		shown := projection(m)
		if m.view != nil && m.view.KindFilter == "summary" && !slices.Equal(sortedResults(m.results), sortedResults(want.Results)) {
			host.results = h.summaries()
		}
		if m.sequence != want.Sequence || shown != projection(host) {
			t.Fatalf("seed %d: after settling, the client at %d shows\n%s\nwhile the host at %d shows\n%s\nschedule:\n%s", seed, m.sequence, shown, want.Sequence, projection(host), strings.Join(log, "\n"))
		}
	}
	t.Logf("%d seeds: %d answers to reads that waited, %d snapshots that kept the cursor back, %d transport failures", settleSeeds, waited, holds, losses)
	if waited == 0 || holds == 0 || losses == 0 {
		t.Fatalf("the schedules never answered a read that waited (%d), kept the cursor back (%d), or lost the host (%d)", waited, holds, losses)
	}
}

// Seed 1947's schedule, reduced: a snapshot the host read before a result
// was created lands after the Results list that shows it, and the snapshot
// a poll asked for meanwhile waited for the slot behind it. The waited
// snapshot replaces what the first one installed, since the host read the
// first one before it, so the new result shows and the cursor reaches it.
func TestASnapshotThatWaitedReplacesTheSnapshotBeforeIt(t *testing.T) {
	h := &storeHost{sequence: 1, next: 1, results: []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	m := readsClient()
	m.socket = ""
	send := func(cmd tea.Cmd, command string) response {
		t.Helper()
		sent := sentBy(cmd)
		index := slices.IndexFunc(sent, func(req response) bool { return req.command == command })
		if index < 0 {
			t.Fatalf("setup: want a %s request, the client sent %d others", command, len(sent))
		}
		return sent[index]
	}
	deliver := func(msg tea.Msg) tea.Cmd {
		next, cmd := m.Update(msg)
		m = next.(model)
		return cmd
	}
	start, cmd := m.snapshot()
	m = start
	deliver(h.answer(send(cmd, "snapshot"), ""))
	first := h.answer(send(deliver(ctrlKey('r')), "snapshot"), "")
	h.sequence, h.results = 2, append([]store.Result{{ID: 2, Kind: "note", Content: "result 2"}}, h.results...)
	if cmd := deliver(h.poll(m)); sentBy(cmd) != nil || !m.reads.inFlight {
		t.Fatalf("setup: the poll's snapshot did not wait for the slot (reads %+v)", m.reads)
	}
	opened, cmd := m.gotoSurface("Results")
	m = opened
	deliver(h.answer(send(cmd, "list-results"), ""))
	cmd = deliver(first)
	if m.sequence != 1 || len(m.results) != 1 {
		t.Fatalf("setup: the first snapshot shows sequence %d results %v", m.sequence, sortedResults(m.results))
	}
	// Ctrl+R asked for the connection list too, which goes first.
	cmd = deliver(h.answer(send(cmd, "list-connections"), ""))
	waited := send(cmd, "snapshot")
	if m.sequence != 1 || len(m.results) != 1 {
		t.Fatalf("setup: the first snapshot shows sequence %d results %v", m.sequence, sortedResults(m.results))
	}
	deliver(h.answer(waited, ""))
	if got := sortedResults(m.results); m.sequence != 2 || !slices.Equal(got, sortedResults(h.results)) {
		t.Fatalf("the snapshot that waited shows sequence %d results %v; the host at 2 holds %v", m.sequence, got, sortedResults(h.results))
	}
}

// A Results list sent before a snapshot and delivered after it is kept by a
// snapshot that waited meanwhile, and is known to include only the position
// it was sent at. The cursor stays where the applied snapshot left it, as
// on main, which never moves it back; the next poll reports the rest.
func TestAWaitedSnapshotNeverMovesTheCursorBack(t *testing.T) {
	h := &storeHost{sequence: 1, next: 1, results: []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	m := readsClient()
	m.socket = ""
	deliver := func(msg tea.Msg) []response {
		next, cmd := m.Update(msg)
		m = next.(model)
		return sentBy(cmd)
	}
	one := func(sent []response, command string) response {
		t.Helper()
		index := slices.IndexFunc(sent, func(req response) bool { return req.command == command })
		if index < 0 {
			t.Fatalf("setup: want a %s request, the client sent %d others", command, len(sent))
		}
		return sent[index]
	}
	start, cmd := m.snapshot()
	m = start
	deliver(h.answer(one(sentBy(cmd), "snapshot"), ""))
	opened, cmd := m.gotoSurface("Results")
	m = opened
	list := one(sentBy(cmd), "list-results")
	h.sequence, h.results = 2, append([]store.Result{{ID: 2, Kind: "note", Content: "result 2"}}, h.results...)
	deliver(h.answer(one(deliver(h.poll(m)), "snapshot"), ""))
	connections, cmd := m.gotoSurface("Connections")
	m = connections
	held := one(sentBy(cmd), "list-connections")
	h.sequence, h.results = 3, append([]store.Result{{ID: 3, Kind: "note", Content: "result 3"}}, h.results...)
	if sent := deliver(h.poll(m)); sent != nil || m.sequence != 2 {
		t.Fatalf("setup: the poll's snapshot did not wait (sequence %d, sent %d)", m.sequence, len(sent))
	}
	stale := list
	stale.err, stale.value = nil, protocol.Response{Results: []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}}
	deliver(stale)
	waited := one(deliver(h.answer(held, "")), "snapshot")
	if deliver(h.answer(waited, "")); m.sequence != 2 || len(m.results) != 1 {
		t.Fatalf("the snapshot that waited left sequence %d results %v; want the list kept at 2", m.sequence, sortedResults(m.results))
	}
	deliver(h.answer(one(deliver(h.poll(m)), "snapshot"), ""))
	if got := sortedResults(m.results); m.sequence != 3 || !slices.Equal(got, sortedResults(h.results)) {
		t.Fatalf("the next poll's snapshot shows sequence %d results %v", m.sequence, got)
	}
}

// A routine inspection sent before a Routines list and delivered after it is
// applied over that list, and a snapshot that waited meanwhile keeps both.
// The inspection is known to include only the position it was sent at, so
// the cursor stays below the list's, and the next poll's snapshot replaces
// the inspected routine with what the host holds.
func TestAWaitedSnapshotHoldsTheCursorForAnItemOverAList(t *testing.T) {
	h := &storeHost{sequence: 1, next: 1, routines: []store.RoutineView{routineView("rt_a", "active")}, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}}
	m := readsClient()
	m.socket = ""
	deliver := func(msg tea.Msg) []response {
		next, cmd := m.Update(msg)
		m = next.(model)
		return sentBy(cmd)
	}
	one := func(sent []response, command string) response {
		t.Helper()
		index := slices.IndexFunc(sent, func(req response) bool { return req.command == command })
		if index < 0 {
			t.Fatalf("setup: want a %s request, the client sent %d others", command, len(sent))
		}
		return sent[index]
	}
	start, cmd := m.snapshot()
	m = start
	deliver(h.answer(one(sentBy(cmd), "snapshot"), ""))
	typed, cmd := typeCommand(t, m, "/routine-inspect rt_a")
	m = typed
	inspection := h.answer(one(sentBy(cmd), "routine-inspect"), "rt_a")
	h.sequence, h.routines = 2, []store.RoutineView{routineView("rt_a", "paused")}
	deliver(h.answer(one(deliver(h.poll(m)), "snapshot"), ""))
	connections, cmd := m.gotoSurface("Connections")
	m = connections
	held := one(sentBy(cmd), "list-connections")
	h.sequence, h.routines = 3, append(slices.Clone(h.routines), routineView("rt_b", "active"))
	if sent := deliver(h.poll(m)); sent != nil {
		t.Fatalf("setup: the poll's snapshot did not wait (sent %d)", len(sent))
	}
	routines, cmd := m.gotoSurface("Routines")
	m = routines
	deliver(h.answer(one(sentBy(cmd), "routine-list"), ""))
	deliver(inspection)
	if got := routineStates(m); got != "rt_a=active rt_b=active" {
		t.Fatalf("setup: the late inspection shows %q", got)
	}
	waited := one(deliver(h.answer(held, "")), "snapshot")
	if deliver(h.answer(waited, "")); m.sequence != 2 {
		t.Fatalf("the snapshot that waited moved the cursor to %d past the inspection read at 1 (routines %q)", m.sequence, routineStates(m))
	}
	deliver(h.answer(one(deliver(h.poll(m)), "snapshot"), ""))
	if got := routineStates(m); m.sequence != 3 || got != "rt_a=paused rt_b=active" {
		t.Fatalf("the next poll's snapshot shows sequence %d routines %q", m.sequence, got)
	}
}
