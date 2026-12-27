package tui

import (
	"cmp"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// storeHost stands in for a host whose store changes: results, tasks,
// routines, provider questions, saved views, memory, skills and projects
// are created, updated, moved, paused, answered or deleted, each change one
// sequence and labelled with it. It answers a request from what it holds
// when the test reads the answer: when the request is sent, or when its
// answer is delivered. Its store holds one update for each sequence from
// floor+1 to sequence, and it answers polls from them as store.Updates
// does.
type storeHost struct {
	sequence  int64
	next      int64
	results   []store.Result
	tasks     []store.WorkTask
	routines  []store.RoutineView
	rows      []store.Connection
	questions []store.ProviderQuestion
	views     []store.View
	memory    []store.Memory
	skills    []store.SkillSource
	projects  []store.Project
	floor     int64
	// history counts the replacements.
	history int
	// limit is how many results a list, a view or a snapshot holds, 100
	// when zero, as in the store; a smaller one scales the store's limits
	// down so that schedules reach them.
	limit int
}

// most is how many results the host's lists, views and snapshots hold.
func (h *storeHost) most() int { return cmp.Or(h.limit, 100) }

// storePosition is where a host's store was when it read an answer: its
// history, which a replacement starts anew, and its sequence in it.
type storePosition struct {
	history  int
	sequence int64
}

// before reports whether p comes before q: in an earlier history, or
// earlier in the same one.
func (p storePosition) before(q storePosition) bool {
	return p.history < q.history || p.history == q.history && p.sequence < q.sequence
}

func (h *storeHost) position() storePosition { return storePosition{h.history, h.sequence} }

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
	return h.viewed("summaries")
}

// viewKinds is the kind of result each of the two saved views the tests
// open shows when it is first saved.
var viewKinds = map[string]string{"summaries": "summary", "notes": "note"}

// openable are the two saved views the tests open, at revision 1.
func openable() []store.View {
	return []store.View{{Name: "notes", KindFilter: "note", Revision: 1}, {Name: "summaries", KindFilter: "summary", Revision: 1}}
}

// saved is saved view name as the host holds it, if it does.
func (h *storeHost) saved(name string) (store.View, bool) {
	index := slices.IndexFunc(h.views, func(view store.View) bool { return view.Name == name })
	if index < 0 {
		return store.View{}, false
	}
	return h.views[index], true
}

// viewed is what saved view name shows of the host's results, oldest
// first, as store.OpenView answers, or nothing if the host has no such
// view.
func (h *storeHost) viewed(name string) []store.Result {
	view, ok := h.saved(name)
	shown := slices.DeleteFunc(slices.Clone(h.results), func(result store.Result) bool { return !ok || result.Kind != view.KindFilter })
	slices.SortFunc(shown, func(a, b store.Result) int { return cmp.Compare(a.ID, b.ID) })
	return shown
}

// snapshot is the host's snapshot now. A list the host holds as nil is not
// carried. As store.Snapshot does, it carries the newest results up to its
// limit and says when there are more.
func (h *storeHost) snapshot() *store.Snapshot {
	results := slices.Clone(h.results)
	slices.SortFunc(results, func(a, b store.Result) int { return cmp.Compare(b.ID, a.ID) })
	truncated := len(results) > h.most()
	if truncated {
		results = results[:h.most()]
	}
	return &store.Snapshot{Sequence: h.sequence, Connections: slices.Clone(h.rows), Results: results, ResultsTruncated: truncated, Board: h.board(), Routines: slices.Clone(h.routines), ProviderQuestions: slices.Clone(h.questions), Views: slices.Clone(h.views), Memory: slices.Clone(h.memory), SkillSources: slices.Clone(h.skills), Projects: slices.Clone(h.projects)}
}

// notSaved is the host's answer to a read of a saved view it does not hold,
// as store.OpenView's error reads.
const notSaved = "sql: no rows in result set"

// answer is the host's answer, from what it holds now, to req, a request
// about subject: a routine, result or task ID, or the name of the saved
// view to open, the summaries view when none is named.
func (h *storeHost) answer(req response, subject string) response {
	req.err, req.value = nil, protocol.Response{}
	switch req.command {
	case "snapshot":
		req.value.Snapshot = h.snapshot()
	case "list-connections":
		req.value.Connections = slices.Clone(h.rows)
	case "inspect-connection":
		row := h.rows[0]
		req.value.Connection, req.value.CredentialState = &row, "ready"
	case "list-results":
		// As store.ListResults, more results than the limit are refused.
		if len(h.results) > h.most() {
			req.err = &protocol.Rejection{Message: fmt.Sprintf("result projection exceeds %d results; narrow it with a view", h.most())}
		} else {
			req.value.Results = slices.Clone(h.results)
		}
	case "open-view", "inspect-view", "evaluate-view":
		name := cmp.Or(subject, "summaries")
		view, ok := h.saved(name)
		switch shown := h.viewed(name); {
		case !ok:
			req.err = &protocol.Rejection{Message: notSaved}
		case req.command == "inspect-view":
			req.value.View = &view
		case req.command == "evaluate-view":
			req.value.ViewEvaluation = &store.ViewEvaluation{View: view}
		case len(shown) > h.most():
			req.err = &protocol.Rejection{Message: fmt.Sprintf("view exceeds %d results; narrow the filter", h.most())}
		default:
			req.value.View, req.value.Results = &view, shown
		}
	case "board":
		req.value.Board = h.board()
	case "routine-list":
		req.value.RoutineViews = slices.Clone(h.routines)
	case "list-provider-questions":
		req.value.ProviderQuestions = slices.Clone(h.questions)
	case "list-views":
		req.value.Views = slices.Clone(h.views)
	case "list-memory-sources":
		req.value.Memories = slices.Clone(h.memory)
	case "list-skill-sources":
		req.value.SkillSources = slices.Clone(h.skills)
	case "list-projects":
		req.value.Projects = slices.Clone(h.projects)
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
	pick := func(n int) int { return rng.IntN(n) }
	switch rng.IntN(15) {
	case 0:
		h.results = append([]store.Result{{ID: id, Kind: []string{"summary", "note"}[rng.IntN(2)], Content: fmt.Sprint("result ", id)}}, h.results...)
		return "a result created"
	case 1:
		if len(h.results) > 0 {
			i := pick(len(h.results))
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
			i := pick(len(h.tasks))
			h.tasks = slices.Clone(h.tasks)
			h.tasks[i].Group = groups[rng.IntN(len(groups))]
			return "a task moved"
		}
	case 5:
		if len(h.tasks) > 0 {
			i := pick(len(h.tasks))
			h.tasks = slices.Delete(slices.Clone(h.tasks), i, i+1)
			return "a task deleted"
		}
	case 6:
		h.routines = append(slices.Clone(h.routines), routineView(fmt.Sprint("rt_", id), "active"))
		return "a routine created"
	case 7:
		if len(h.routines) > 0 {
			return h.changeRoutine(rng, h.routines[pick(len(h.routines))].Routine.RoutineID)
		}
	case 8:
		if len(h.routines) > 0 {
			i := pick(len(h.routines))
			h.routines = slices.Delete(slices.Clone(h.routines), i, i+1)
			return "a routine deleted"
		}
	case 9:
		asked := question(fmt.Sprint("pq_", id), "pending")
		asked.UpdatedAt = id
		h.questions = append(slices.Clone(h.questions), asked)
		return "a provider question asked"
	case 10:
		// A question is answered once and never asked again, as the
		// client's projection assumes.
		if i := slices.IndexFunc(h.questions, func(q store.ProviderQuestion) bool { return q.State == "pending" }); i >= 0 {
			h.questions = slices.Clone(h.questions)
			h.questions[i].State, h.questions[i].UpdatedAt = "answered", id
			return "a provider question answered"
		}
	case 11:
		name := fmt.Sprint("view ", id)
		if rng.IntN(3) == 0 {
			name = []string{"summaries", "notes"}[rng.IntN(2)]
		}
		if _, ok := h.saved(name); !ok && (len(h.views) == 0 || rng.IntN(2) == 0) {
			h.views = append(slices.Clone(h.views), store.View{Name: name, KindFilter: []string{"summary", "note"}[rng.IntN(2)], Revision: id})
			return name + " saved"
		}
		// Another writer saves a new revision of a view, which can show the
		// other kind.
		i := pick(len(h.views))
		h.views = slices.Clone(h.views)
		h.views[i].Revision, h.views[i].KindFilter = id, []string{"summary", "note"}[rng.IntN(2)]
		return h.views[i].Name + " revised"
	case 12:
		if len(h.memory) == 0 || rng.IntN(2) == 0 {
			h.memory = append(slices.Clone(h.memory), store.Memory{Name: fmt.Sprint("memory ", id), Scope: "space", Content: fmt.Sprint("memory ", id), Revision: id})
			return "a memory written"
		}
		i := pick(len(h.memory))
		h.memory = slices.Clone(h.memory)
		h.memory[i].Content, h.memory[i].Revision = fmt.Sprint("revised ", id), id
		return "a memory revised"
	case 13:
		if len(h.skills) == 0 || rng.IntN(2) == 0 {
			h.skills = append(slices.Clone(h.skills), store.SkillSource{Name: fmt.Sprint("skill ", id), Root: fmt.Sprint("/skills/", id), Revision: id})
			return "a skill source saved"
		}
		i := pick(len(h.skills))
		h.skills = slices.Clone(h.skills)
		h.skills[i].Revision = id
		return "a skill source revised"
	case 14:
		h.projects = append(slices.Clone(h.projects), store.Project{Name: fmt.Sprint("project ", id), Root: fmt.Sprint("/projects/", id), Revision: id})
		return "a project saved"
	}
	h.sequence--
	h.next--
	return "no change"
}

// changeRoutine pauses, resumes or deletes routine id, chosen by rng; the
// caller has moved the host to the change's sequence.
func (h *storeHost) changeRoutine(rng *rand.Rand, id string) string {
	i := slices.IndexFunc(h.routines, func(view store.RoutineView) bool { return view.Routine.RoutineID == id })
	if rng.IntN(3) == 0 {
		h.routines = slices.Delete(slices.Clone(h.routines), i, i+1)
		return "routine " + id + " deleted"
	}
	h.routines = slices.Clone(h.routines)
	h.routines[i].Routine.State = map[string]string{"active": "paused", "paused": "active"}[h.routines[i].Routine.State]
	return "routine " + id + " paused or resumed"
}

// replace replaces the store with one at sequence, whose next change is
// sequence+1, holding an update for every sequence up to it, or with gapped
// only the last. Nothing tells the client: a poll finds out only as
// store.Updates does.
func (h *storeHost) replace(sequence int64, gapped bool) {
	h.sequence, h.floor = sequence, 0
	if gapped {
		h.floor = max(sequence-1, 0)
	}
	h.history++
}

// poll answers a poll from m's cursor as store.Updates does: told to
// resynchronize when the cursor is above the latest update, when the
// updates after it skip a sequence, or when there are none but the cursor
// is below the latest; otherwise up to 128 updates after the cursor.
func (h *storeHost) poll(m model) pollResponse {
	after, resnapshot := m.sequence, pollResponse{updates: &store.Updates{Items: []store.Update{}, Resnapshot: true}}
	if after > h.sequence {
		return resnapshot
	}
	items := []store.Update{}
	for sequence := max(after, h.floor) + 1; sequence <= h.sequence && len(items) < 128; sequence++ {
		if sequence != after+1+int64(len(items)) {
			return resnapshot
		}
		items = append(items, store.Update{Sequence: sequence, Kind: "results"})
	}
	if len(items) == 0 && after < h.sequence {
		return resnapshot
	}
	return pollResponse{updates: &store.Updates{Items: items}}
}

// held is a request the client sent and the host has not answered: about
// is its subject, and read, if set, the answer the host read when it was
// sent, at store position readAt. known and history are what the harness
// tracks the client to have known of its store when it sent the request,
// knownFrom the host's store that knowledge came from;
// results numbers a Results list or a read of a saved view among those
// sent, whose about is the view it reads, empty for a list, and order
// numbers it among every request sent. wrote and tells are the run's
// counts when it was sent (settleRun), and lost the run's count of the
// host's absences of the view about when the host read it. alone is set on
// a read of a view sent while no other was held, until another is sent.
type held struct {
	req       response
	about     string
	alone     bool
	read      *response
	readAt    storePosition
	lost      int
	known     int64
	knownFrom int
	history   int
	results   int
	order     int
	wrote     int
	tells     int
}

// listWrite is an answer that wrote lists a snapshot carries, read from
// the host's store history.
type listWrite struct {
	lists   []piece
	history int
}

// selectionOf is what m selects in list p: the operator's selection, which
// a snapshot that leaves p must leave too.
func selectionOf(m model, p piece) string {
	switch p {
	case pieceResults:
		return fmt.Sprint(m.selectedResultID)
	case pieceBoard:
		return fmt.Sprint(m.selectedTaskID, m.taskGroup)
	case pieceRoutines:
		return m.selectedRoutineID
	case pieceQuestions:
		return m.selectedQuestionID
	case pieceViews:
		return m.selectedViewName
	case pieceMemory:
		return m.selectedMemoryKey
	case pieceSkills:
		return m.selectedSkillName
	case pieceProjects:
		return m.activeProject
	}
	return ""
}

// selectedShown reports whether m shows, in list p, what before selected
// there: a selection the client keeps while it is shown.
func selectedShown(m model, p piece, before model) bool {
	switch p {
	case pieceResults:
		return slices.ContainsFunc(m.results, func(result store.Result) bool { return result.ID == before.selectedResultID })
	case pieceBoard:
		return findTask(m.board, before.selectedTaskID) != nil
	case pieceRoutines:
		return slices.ContainsFunc(m.routines, func(view store.RoutineView) bool { return view.Routine.RoutineID == before.selectedRoutineID })
	case pieceQuestions:
		return slices.ContainsFunc(m.questions, func(q store.ProviderQuestion) bool { return q.QuestionID == before.selectedQuestionID })
	case pieceViews:
		return slices.ContainsFunc(m.views, func(view store.View) bool { return view.Name == before.selectedViewName })
	case pieceMemory:
		return slices.ContainsFunc(m.effectiveMemorySources(), func(memory store.Memory) bool { return memoryKey(memory) == before.selectedMemoryKey })
	case pieceSkills:
		return slices.ContainsFunc(m.effectiveSkillSources(), func(skill store.SkillSource) bool { return skill.Name == before.selectedSkillName })
	case pieceProjects:
		return slices.ContainsFunc(m.projects, func(project store.Project) bool { return project.Root == before.activeProject })
	}
	return false
}

// shown is how many rows m shows in list p: the memory and skills of the
// active project, every task on the board whatever group is focused.
func shown(m model, p piece) int {
	switch p {
	case pieceResults:
		return len(m.results)
	case pieceBoard:
		return len(allBoardTasks(m.board))
	case pieceRoutines:
		return len(m.routines)
	case pieceQuestions:
		return len(m.questions)
	case pieceViews:
		return len(m.views)
	case pieceMemory:
		return len(m.effectiveMemorySources())
	case pieceSkills:
		return len(m.effectiveSkillSources())
	case pieceProjects:
		return len(m.projects)
	}
	return 0
}

// projection is what the client shows as the results: rows, the saved view
// they were read from, nil for the newest results, and whether they are a
// truncated projection.
type projection struct {
	rows      []store.Result
	from      *store.View
	truncated bool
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

// settledLists are the lists a snapshot carries that the settle test
// compares, and listNames names them.
var (
	settledLists = []piece{pieceResults, pieceBoard, pieceRoutines, pieceQuestions, pieceViews, pieceMemory, pieceSkills, pieceProjects}
	listNames    = map[piece]string{pieceResults: "results", pieceBoard: "tasks", pieceRoutines: "routines", pieceQuestions: "provider questions", pieceViews: "views", pieceMemory: "memory", pieceSkills: "skills", pieceProjects: "projects"}
)

// shownList is what m shows of list p, in a stable order.
func shownList(m model, p piece) string {
	sorted := func(out []string) string { slices.Sort(out); return fmt.Sprint(out) }
	var out []string
	switch p {
	case pieceResults:
		return fmt.Sprint(sortedResults(m.results))
	case pieceBoard:
		return fmt.Sprint(sortedTasks(m.board))
	case pieceRoutines:
		return fmt.Sprint(sortedRoutines(m.routines))
	case pieceQuestions:
		for _, q := range m.questions {
			out = append(out, q.QuestionID+"="+q.State)
		}
	case pieceViews:
		for _, view := range m.views {
			out = append(out, fmt.Sprintf("%s:%d", view.Name, view.Revision))
		}
	case pieceMemory:
		for _, memory := range m.memory {
			out = append(out, memory.Name+"="+memory.Content)
		}
	case pieceSkills:
		for _, skill := range m.skills {
			out = append(out, fmt.Sprintf("%s:%d", skill.Name, skill.Revision))
		}
	case pieceProjects:
		for _, project := range m.projects {
			out = append(out, project.Name)
		}
	}
	return sorted(out)
}

// shownBy is a model showing snapshot's lists and rows.
func shownBy(snapshot *store.Snapshot) model {
	return model{results: snapshot.Results, board: snapshot.Board, routines: snapshot.Routines, questions: snapshot.ProviderQuestions, views: snapshot.Views, memory: snapshot.Memory, skills: snapshot.SkillSources, projects: snapshot.Projects, connections: snapshot.Connections}
}

// listsWritten are the lists a successful answer to command replaces or
// writes an item into.
func listsWritten(command string) []piece {
	switch command {
	case "list-results", "open-view":
		return []piece{pieceResults}
	case "board":
		return []piece{pieceBoard}
	case "routine-list", "routine-inspect":
		return []piece{pieceRoutines}
	case "list-provider-questions":
		return []piece{pieceQuestions}
	case "list-views":
		return []piece{pieceViews}
	case "list-memory-sources":
		return []piece{pieceMemory}
	case "list-skill-sources":
		return []piece{pieceSkills}
	case "list-projects":
		return []piece{pieceProjects}
	}
	return nil
}

// settleRun drives a client against a storeHost: events send requests,
// which are held until released, and each is read by the host when it is
// sent, if readNow says so, or when its answer is delivered.
//
// It tracks, from the operator's acts and the host's answers alone, which
// results the operator chose: opening Results chooses the newest results,
// and a /view-open the client sends chooses that view, whatever the host
// answers to either; no snapshot ends the choice. It numbers the reads of
// results as they are sent, and judges each answer by the source it read
// against the source chosen when it arrives: a Results list applies while
// the newest results are chosen unless a later list applied, and a read of
// the chosen view unless a read of a view sent after it was answered while
// that view was chosen, under any choice. A read of the chosen view that
// was alone, by its own record of the reads of views it holds, and that
// the host found not saved ends the choice, with the newest results it
// last saw a snapshot or list install. From those, and from
// the snapshots that apply and install their results, it records the
// projection the client shows, and expects the rows marked as last read
// once a read of the chosen source failed, a read of the chosen view or a
// Results list while the rows are not the newest results the client last
// received, until rows of the chosen source show or the operator chooses
// another source. It fails a run when the operator
// opens Results or types /view-open with nothing outstanding and no read
// is sent, or when a read of a view names another view than the one the
// operator typed or chose. It tracks what the client knows of its store
// from the polls and snapshots it delivers, and expects a snapshot that
// applies to set the cursor to its own sequence, or, sent before the
// latest resynchronization, to leave it. From its own record of what was
// sent and delivered, never the client's, it judges each answer that
// writes a list, board or item a snapshot carries, and expects a snapshot
// that applies after such an answer was delivered while it was in flight
// to leave that list, and every selection in it, exactly as shown, even
// when the snapshot starts a new store history, to replace every other
// list it carries with its own, and to owe a confirmation until a snapshot
// applies that owes none, which settling must reach. It records the result
// and the task the operator selected, and expects each still selected
// after settling unless a projection the harness recorded left it out;
// after every step it expects each selection, in every list a snapshot
// carries, unchanged while what it selects is still shown, and, in each of
// those lists that shows any row, naming a row shown: the memory and skills
// of the active project, a task anywhere on the board. Independently of
// how it judges the answers, it records the operator's latest choice and,
// when that choice was a view whose open the host answered with success
// and the host has saved the view ever since it read that, expects the
// client to end with that view chosen, showing rows of it, unmarked unless
// the latest read of it was refused or lost, the host's unless the
// comparison with the host is skipped (below); and, where it compares
// with the host, no view chosen that the host does not save, unless the
// latest read of it was refused or lost and the rows are marked.
//
// Two things the settle test does not compare (differences):
//
//   - An answer the host read before the store reached the position of the
//     snapshot that last applied, at an earlier sequence or from a store
//     since replaced, delivered after that snapshot applied. Main applies
//     that older answer over the newer snapshot too, and keeps it until the
//     next event takes a snapshot. A list such an answer replaced whole is
//     stale from that delivery until the next snapshot that applies and
//     writes it, or the next answer that replaces it whole and was read at
//     or after that sequence, whatever either leaves shown; only a later
//     older answer makes it stale again. A routine such an inspection
//     upserted is stale on its own, the rest of the list compared, until
//     a snapshot or Routines list read since, or a newer inspection of it,
//     replaces it. So whether a list is compared never depends on what it
//     shows, and an answer delivered before a snapshot applies is never
//     excluded by that snapshot. For the results this applies only while
//     the newest results are chosen.
//   - The host's lists and connection rows once the client never applied,
//     as of its own store history, a snapshot the host read from its
//     current store, and nothing told it of that store, or a poll told it
//     and the snapshot it sent then failed with no confirmation owed: a
//     store replaced at the client's own sequence reports nothing to its
//     polls, nor to main's, and nothing asks again for a resynchronization
//     snapshot rejected or lost once no poll reports anything new. Told
//     means a poll from the current store resynchronized or reported an
//     update, or a snapshot applied owing a confirmation for an answer
//     read from that store and delivered while it was in flight; a
//     confirmation is asked for until one applies, so its failure never
//     forgets the telling, and once told the client must end on a snapshot
//     of the current store. The results are still compared with the
//     projection recorded, as are the cursor, the choice, the marker, and
//     both surfaces.
//
// The results are always compared with the projection the harness recorded
// as applied: rows, source and truncation; while the rows are marked as
// last read, that is all they are compared with.
type settleRun struct {
	t       *testing.T
	h       *storeHost
	m       model
	now     time.Time
	pending []held
	log     []string
	readNow func(req response) bool
	// replacedAt is, for each list, the store position of the last
	// snapshot that applied; stale marks a list an older answer wrote
	// after that, and staleRoutines the routines an older inspection did.
	replacedAt    map[piece]storePosition
	stale         map[piece]bool
	staleRoutines map[string]bool
	// readAt is the store position each list's last whole write was read
	// at.
	readAt map[piece]storePosition
	// known and history are what the client knows of its store: the
	// highest sequence a poll reported or a snapshot applied, in the
	// store history its resynchronizations and backwards snapshots count;
	// knownFrom is the host's store known came from.
	known     int64
	knownFrom int
	history   int
	// view is the saved view the operator chose as the results, or none;
	// sent numbers the reads of results, judged the reads of views
	// answered while the view each read was chosen, listed the latest
	// Results list applied, shown the projection the client shows, latest whether
	// they are the newest results the client last received, and marked is
	// set after a failed read of the chosen source until rows of it show.
	// failViews fails every read of the view the client sends on its own,
	// with failure.
	view                     string
	sent, listed, requests   int
	chosenAt                 int
	judged                   []int
	shown                    projection
	marked, failViews        bool
	latest                   bool
	failure                  error
	views, reread, inspected int
	failed, refusedLists     int
	reopened, refreshed      int
	// seen is the store history of the last snapshot the client applied
	// in its own current history, and seed the run's seed.
	seen int
	seed uint64
	// writes are the answers that wrote a list, board or item a snapshot
	// carries, in delivery order; confirm is set while the last snapshot
	// that applied did so after such an answer was delivered while it was
	// in flight, until one applies after none was; snapshots counts the
	// snapshots sent. requests numbers the requests sent, and chosenAt is
	// the number of the read the operator's choice of view sent.
	// pickedResult and pickedTask are the result and the task the operator
	// last selected, zero once a projection recorded left them out. newest
	// is the newest results the client last received: those of the last
	// snapshot that applied and installed or kept them, or of a Results
	// list applied since.
	newest                   projection
	writes                   []listWrite
	confirm                  bool
	snapshots                int
	pickedResult, pickedTask int64
	// toldIn is the host's store that something last told the client of,
	// -1 when nothing did or a snapshot sent since failed, and tells how
	// many times something did.
	toldIn, tells int
	// lostIn is the host's store a snapshot that failed was sent once
	// something told the client of, with no confirmation owed, -1 when
	// none: nothing asks again (rule 2's recovery limit), so after settling
	// the operator refreshes, as Ctrl+R is the remedy for a failed read.
	lostIn int
	// hidden counts the tellings a snapshot of a replaced store hid.
	hidden int
	// lost counts, for each of the two views the operator opens, the store
	// changes after which the host did not save it. chosen is the
	// operator's latest choice of results, as the operator made it, and
	// opened the view whose read that choice sent, once its answer was
	// delivered as a success the host read with the view's absences at
	// openedLost, until the operator chooses again. lastRead is, for each
	// view, the latest sent of the reads of it delivered, and whether it
	// failed other than as not saved: rejected or unable to reach the host.
	lost       map[string]int
	chosen     string
	opened     string
	openedLost int
	lastRead   map[string]viewRead
	// operatorOpens counts the runs the operator-open check applied to, and
	// slot numbers the latest connection read sent, the one in flight until
	// its answer is delivered.
	operatorOpens, slot int
	// waited counts answers to reads that waited, losses transport
	// failures, windows inspections inside a waited snapshot's window
	// followed by a change to the routine, readAtSend requests the host
	// read when sent, backwards snapshots below what the client knew when
	// it sent them, and confirmed the snapshots that owed one more.
	waited, losses, windows, readAtSend, backwards, confirmed int
}

// newSettleRun is a run against h whose client has applied h's snapshot.
func newSettleRun(t *testing.T, h *storeHost, readNow func(req response) bool) *settleRun {
	r := &settleRun{t: t, h: h, now: time.Unix(1_800_000_000, 0), readNow: readNow, replacedAt: map[piece]storePosition{}, stale: map[piece]bool{}, staleRoutines: map[string]bool{}, readAt: map[piece]storePosition{}, toldIn: -1, lostIn: -1, lost: map[string]int{}, lastRead: map[string]viewRead{}}
	r.m = readsClient()
	r.m.socket, r.m.width = "", 100
	r.m.clock = func() time.Time { return r.now }
	r.m.selectedConnectionID = "cn_a"
	r.step("start", r.m.snapshot, "")
	return r
}

// viewRead is a read of a saved view the harness delivered: its number
// among the reads of results sent, and whether it failed other than as not
// saved.
type viewRead struct {
	results int
	failed  bool
}

// settleHost is a host at sequence 1 with one connection, one routine, the
// summaries and notes views, and an empty list of every other kind a
// snapshot carries.
func settleHost() *storeHost {
	return &storeHost{sequence: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, routines: []store.RoutineView{routineView("rt_0", "active")}, results: []store.Result{}, questions: []store.ProviderQuestion{}, views: openable(), memory: []store.Memory{}, skills: []store.SkillSource{}, projects: []store.Project{}}
}

// choose records the operator's choice of the results: view, or the
// newest results when it is empty.
func (r *settleRun) choose(view string) {
	r.view, r.marked = view, r.marked && view == r.view
}

// show records rows from source from, truncated or not, as the results the
// client shows; rows of the chosen source end the marker, and the newest
// results are the latest.
func (r *settleRun) show(rows []store.Result, from *store.View, truncated bool) {
	r.shown, r.latest = projection{rows: slices.Clone(rows), from: from, truncated: truncated}, from == nil
	if from == nil {
		r.newest = r.shown
	}
	if !slices.ContainsFunc(rows, func(result store.Result) bool { return result.ID == r.pickedResult }) {
		r.pickedResult = 0
	}
	if sourceName(from) == r.view {
		r.marked = false
	}
}

// sourceName is the saved view a projection was read from, or empty for
// the newest results.
func sourceName(from *store.View) string {
	if from == nil {
		return ""
	}
	return from.Name
}

// step runs do, logged as name, and holds every request the client sends in
// reply. A /view-open the client sends is the operator choosing that view.
func (r *settleRun) step(name string, do func() (model, tea.Cmd), about string) {
	r.log = append(r.log, name)
	before := r.m
	var cmd tea.Cmd
	r.m, cmd = do()
	for _, list := range settledLists {
		// A task's group follows the task.
		selection := func(m model) string {
			return cmp.Or(map[bool]string{true: fmt.Sprint(m.selectedTaskID)}[list == pieceBoard], selectionOf(m, list))
		}
		if selectedShown(r.m, list, before) && selection(r.m) != selection(before) {
			r.t.Fatalf("seed %d: %s moved the selection in the %s from %q, still shown, to %q\n%s", r.seed, name, listNames[list], selection(before), selection(r.m), strings.Join(r.log, "\n"))
		}
		if shown(r.m, list) > 0 && !selectedShown(r.m, list, r.m) {
			r.t.Fatalf("seed %d: after %s the %s select %q, which is not among the %d shown\n%s", r.seed, name, listNames[list], selection(r.m), shown(r.m, list), strings.Join(r.log, "\n"))
		}
	}
	for _, req := range sentBy(cmd) {
		r.requests++
		p := held{req: req, about: about, known: r.known, knownFrom: r.knownFrom, history: r.history, order: r.requests, wrote: len(r.writes), tells: r.tells}
		// One connection read is in flight at a time: one sent while
		// another is held abandons that one, whose answer then answers
		// nothing.
		if req.readToken != 0 {
			r.slot = p.order
		}
		if req.command == "open-view" {
			p.alone = !slices.ContainsFunc(r.pending, func(q held) bool { return q.req.command == "open-view" })
			for i := range r.pending {
				if r.pending[i].req.command == "open-view" {
					r.pending[i].alone = false
				}
			}
		}
		if req.command == "snapshot" {
			r.snapshots++
		}
		switch {
		case req.own:
			// The client reads again the view the operator chose.
			p.about = r.view
			r.reread++
		case req.command == "open-view":
			r.choose(about)
			r.chosen, r.chosenAt, r.opened = about, p.order, ""
		case req.command == "list-results":
			p.about = ""
		}
		if req.command == "open-view" && req.name != p.about {
			r.t.Fatalf("seed %d: a read of the %s view names %q\n%s", r.seed, p.about, req.name, strings.Join(r.log, "\n"))
		}
		if resultsRequest(req.command) {
			r.sent++
			p.results = r.sent
		}
		if r.readNow(req) {
			read := r.h.answer(req, p.about)
			p.read, p.readAt, p.lost = &read, r.h.position(), r.lost[p.about]
			r.readAtSend++
		}
		r.pending = append(r.pending, p)
	}
}

// deliver delivers msg to the client.
func (r *settleRun) deliver(msg tea.Msg) func() (model, tea.Cmd) {
	return func() (model, tea.Cmd) {
		next, cmd := r.m.Update(msg)
		return next.(model), cmd
	}
}

// poll delivers the host's answer to a poll from the client's cursor, and
// records what it tells the client of its store.
func (r *settleRun) poll() func() (model, tea.Cmd) {
	polled := r.h.poll(r.m)
	// A poll that finds no update after a cursor below a sequence an
	// earlier poll reported resynchronizes as one told to does; either, or
	// one that reports an update, tells the client of the host's store.
	// Whether it tells is decided before a resynchronization forgets what
	// the client knew.
	updates := polled.updates
	below := r.m.sequence < r.known
	told := updates.Resnapshot || len(updates.Items) > 0 || below
	if updates.Resnapshot || len(updates.Items) == 0 && below {
		r.history, r.known, r.knownFrom = r.history+1, 0, r.h.history
	} else if n := len(updates.Items); n > 0 && updates.Items[n-1].Sequence > r.known {
		r.known, r.knownFrom = updates.Items[n-1].Sequence, r.h.history
	}
	if told {
		r.tell()
	}
	return r.deliver(polled)
}

// tell records that something told the client of the host's current store.
func (r *settleRun) tell() {
	r.toldIn = r.h.history
	r.tells++
}

// openResults opens the Results surface, which chooses the newest results.
func (r *settleRun) openResults() { r.open("Results") }

// open opens surface; Results chooses the newest results, and sends a
// Results list.
func (r *settleRun) open(surface string) {
	if surface == "Results" {
		r.choose("")
		r.chosen, r.opened = "", ""
	}
	sent := r.sent
	r.step("open "+surface, func() (model, tea.Cmd) { return r.m.gotoSurface(surface) }, "")
	if surface == "Results" && r.sent == sent {
		r.t.Fatalf("seed %d: opening Results sent no Results list\n%s", r.seed, strings.Join(r.log, "\n"))
	}
}

// openView types /view-open name; with nothing outstanding, the client
// must send a read of that view.
func (r *settleRun) openView(name string) {
	idle, sent := !r.m.busy && r.m.pending == nil, r.sent
	r.step("open the "+name+" view", r.typed("/view-open "+name), name)
	if idle && (r.sent != sent+1 || r.view != name) {
		r.t.Fatalf("seed %d: /view-open %s sent %d reads of results\n%s", r.seed, name, r.sent-sent, strings.Join(r.log, "\n"))
	}
}

// typed submits text from the composer.
func (r *settleRun) typed(text string) func() (model, tea.Cmd) {
	return func() (model, tea.Cmd) { return typeCommand(r.t, r.m, text) }
}

// change makes one store change and logs it.
func (r *settleRun) change(rng *rand.Rand) {
	r.log = append(r.log, r.h.change(rng))
	r.absences()
}

// absences counts each of the two views the operator opens that the host
// no longer saves.
func (r *settleRun) absences() {
	for _, view := range openable() {
		if _, ok := r.h.saved(view.Name); !ok {
			r.lost[view.Name]++
		}
	}
}

// replace replaces the store with one at a sequence no higher than the
// old one's, holding what up to three more changes made of the old one's
// lists, sometimes without one of the two views the operator opens, and
// with every update up to that sequence or only the last; and logs it.
//
// Before the replacement the host reads, from the old store, every held
// snapshot not yet read, or every other held request not yet read, so the
// snapshot and the answers delivered while it is in flight come from
// different stores in either order (review 20's frozen read).
func (r *settleRun) replace(rng *rand.Rand) {
	if freeze := rng.IntN(4); freeze < 2 {
		for i, p := range r.pending {
			if p.read == nil && (p.req.command == "snapshot") == (freeze == 0) {
				read := r.h.answer(p.req, p.about)
				r.pending[i].read, r.pending[i].readAt, r.pending[i].lost = &read, r.h.position(), r.lost[p.about]
			}
		}
	}
	sequence := rng.Int64N(r.h.sequence + 1)
	for range rng.IntN(3) + 1 {
		r.h.change(rng)
	}
	without := ""
	if rng.IntN(4) == 0 {
		without = []string{"summaries", "notes"}[rng.IntN(2)]
		r.h.views = slices.DeleteFunc(slices.Clone(r.h.views), func(view store.View) bool { return view.Name == without })
		without = " without " + without
	}
	gapped := rng.IntN(2) == 0
	r.h.replace(sequence, gapped)
	r.absences()
	r.log = append(r.log, fmt.Sprintf("the store replaced at %d%s%s", sequence, without, map[bool]string{true: ", gapped", false: ""}[gapped]))
}

// held is the index of the first, or with last the last, request of
// command held.
func (r *settleRun) held(command string, last bool) int {
	r.t.Helper()
	index := slices.IndexFunc(r.pending, func(p held) bool { return p.req.command == command })
	if last {
		for i, p := range r.pending {
			if p.req.command == command {
				index = i
			}
		}
	}
	if index < 0 {
		r.t.Fatalf("no %s request is held\n%s", command, strings.Join(r.log, "\n"))
	}
	return index
}

// release delivers the answer to the request held at index i, with outcome
// in place of the host's answer if it is set; a read of the view the
// client sends on its own fails while failViews is set.
func (r *settleRun) release(i int, outcome error) {
	p := r.pending[i]
	r.pending = slices.Delete(r.pending, i, i+1)
	answer, readAt := p.read, p.readAt
	name := "the answer to " + p.req.command
	if p.req.own {
		name = "the answer to the client's own open-view"
		if r.failViews {
			outcome = r.failure
		}
	}
	if answer == nil {
		read := r.h.answer(p.req, p.about)
		answer, readAt, p.lost = &read, r.h.position(), r.lost[p.about]
	} else {
		name += fmt.Sprintf(" read at %d", readAt.sequence)
		if readAt.history != r.h.history {
			name += fmt.Sprintf(" of store %d", readAt.history)
		}
	}
	msg := *answer
	if outcome != nil {
		msg.err, msg.value = outcome, protocol.Response{}
		name += ": " + outcome.Error()
	} else if msg.err != nil {
		name += ": " + msg.err.Error()
	}
	answers := p.req.readToken != 0 && p.order == r.slot
	// A snapshot below what the client knew of its own store history when
	// it sent it was read from a store since replaced: it starts a new
	// history before it applies.
	snapshot := msg.value.Snapshot
	current := p.history == r.history
	backwards := msg.err == nil && snapshot != nil && current && snapshot.Sequence < p.known
	if answers && r.m.reads.inFlightAsked < r.m.reads.inFlightSent {
		r.waited++
	}
	if msg.err != nil && rejectionOf(msg.err) == nil {
		r.losses++
	}
	if p.req.own && msg.err != nil {
		r.failed++
	}
	missing := msg.err != nil && msg.err.Error() == notSaved
	if last, ok := r.lastRead[p.about]; p.req.command == "open-view" && (!ok || p.results > last.results) {
		r.lastRead[p.about] = viewRead{results: p.results, failed: msg.err != nil && !missing}
	}
	if msg.command == "list-results" && rejectionOf(msg.err) != nil {
		r.refusedLists++
	}
	// A snapshot that applies changes what the client knows of its store
	// before anything its answer sends.
	before := r.m.sequence
	applies := answers && msg.err == nil && snapshot != nil && (snapshot.Sequence >= before || backwards)
	if answers && backwards {
		r.backwards++
		r.history, r.known = r.history+1, 0
	}
	if applies && current && snapshot.Sequence >= r.known {
		// A snapshot read from a store since replaced, at or above what a
		// poll told the client of the current one, looks to the client, as
		// to main, like that store's: the current store's polls from its
		// sequence report nothing until the store passes it, so the telling
		// is hidden.
		if readAt.history != r.h.history && r.toldIn == r.h.history {
			r.toldIn = -1
			r.hidden++
		}
		r.seen, r.known, r.knownFrom = readAt.history, snapshot.Sequence, readAt.history
	} else if applies && current {
		r.seen = readAt.history
	}
	// A snapshot that applies after an answer that wrote a list, board or
	// item was delivered while it was in flight leaves what that answer
	// wrote, even one that starts a new history, and owes a confirmation,
	// since
	// the host may have read either first; it tells the client of the store
	// any such answer was read from. Each answered poll asks for the
	// confirmation until one applies, so only a snapshot sent once a poll
	// told the client of a store, with no confirmation owed, forgets the
	// telling when it fails: nothing asks again.
	written := r.writes[min(p.wrote, len(r.writes)):]
	kept := map[piece]bool{}
	for _, w := range written {
		for _, list := range w.lists {
			kept[list] = applies
		}
	}
	owes := applies && len(written) > 0
	if owes && slices.ContainsFunc(written, func(w listWrite) bool { return w.history == r.h.history }) {
		r.tell()
	}
	// A snapshot that applies installs its results while the newest
	// results are chosen, unless it leaves them; one that applies while a
	// view is chosen, whatever saved views it carries, leaves rows that are
	// not the latest, and its results, unless it leaves them, are the
	// newest the client received.
	installs := applies && r.view == "" && snapshot.Results != nil && !kept[pieceResults]
	switch {
	case installs:
		r.show(snapshot.Results, nil, snapshot.ResultsTruncated)
	case applies && r.view != "" && snapshot.Results != nil:
		r.latest = false
		if !kept[pieceResults] {
			r.newest = projection{rows: slices.Clone(snapshot.Results), truncated: snapshot.ResultsTruncated}
		}
	}
	shownBefore, selectedBefore := map[piece]string{}, map[piece]string{}
	for _, list := range settledLists {
		shownBefore[list], selectedBefore[list] = shownList(r.m, list), selectionOf(r.m, list)
	}
	r.step(name, r.deliver(msg), "")
	// The operator's open succeeding is recorded from the host's answer
	// alone.
	if p.req.command == "open-view" && !p.req.own && p.order == r.chosenAt && p.about == r.chosen && msg.err == nil {
		r.opened, r.openedLost = p.about, p.lost
	}
	if p.req.command == "snapshot" && answers && msg.err != nil && p.tells == r.tells && !r.confirm && r.tells > 0 {
		r.lostIn = r.toldIn
	}
	if applies {
		if owes {
			r.confirmed++
		}
		r.confirm = owes
		if r.m.reads.confirm != owes {
			r.t.Fatalf("seed %d: the snapshot at %d that applied after %d answers delivered while it was in flight owes a confirmation %t, want %t\n%s", r.seed, snapshot.Sequence, len(written), r.m.reads.confirm, owes, strings.Join(r.log, "\n"))
		}
		for _, list := range settledLists {
			switch {
			case kept[list]:
				// The projects choose which memory and skills show.
				dependent := (list == pieceMemory || list == pieceSkills) && !kept[pieceProjects]
				if shownList(r.m, list) != shownBefore[list] || !dependent && selectionOf(r.m, list) != selectedBefore[list] {
					r.t.Fatalf("seed %d: the snapshot at %d replaced the %s written after it was sent: %s selecting %q, was %s selecting %q\n%s", r.seed, snapshot.Sequence, listNames[list], shownList(r.m, list), selectionOf(r.m, list), shownBefore[list], selectedBefore[list], strings.Join(r.log, "\n"))
				}
			case list == pieceQuestions, list == pieceResults && !installs:
			case shownList(r.m, list) != shownList(shownBy(snapshot), list):
				r.t.Fatalf("seed %d: the snapshot at %d left the %s: %s, want its own %s\n%s", r.seed, snapshot.Sequence, listNames[list], shownList(r.m, list), shownList(shownBy(snapshot), list), strings.Join(r.log, "\n"))
			}
		}
		if !kept[pieceBoard] && findTask(snapshot.Board, r.pickedTask) == nil {
			r.pickedTask = 0
		}
	}
	if msg.err == nil && msg.value.Board != nil && findTask(msg.value.Board, r.pickedTask) == nil {
		r.pickedTask = 0
	}
	// A Results list applies while the newest results are chosen, unless a
	// later list applied; failed while the rows are not the newest results
	// the client last received, it marks them. A read of the chosen view
	// sent while no other read of a view was held, and answered before
	// another was sent, that the host found not saved ends the choice, and
	// the newest results the client received show. Otherwise it applies
	// unless a read of a view sent after it was judged, under any choice;
	// failed, it marks the rows.
	switch command := p.req.command; {
	case command == "list-results" && (r.view != "" || p.results < r.listed):
		return
	case command == "list-results" && msg.err != nil:
		r.marked = r.marked || !r.latest
		return
	case command == "list-results":
		r.listed = p.results
		r.show(msg.value.Results, nil, false)
	case command == "open-view" && p.about != r.view:
		return
	case command == "open-view" && p.alone && missing:
		r.choose("")
		r.show(r.newest.rows, nil, r.newest.truncated)
		return
	case command == "open-view" && slices.ContainsFunc(r.judged, func(n int) bool { return n > p.results }):
		return
	case command == "open-view":
		r.judged = append(r.judged, p.results)
		if msg.err != nil {
			r.marked = true
			return
		}
		r.show(msg.value.Results, msg.value.View, false)
	}
	if msg.err != nil {
		return
	}
	if snapshot != nil {
		// A snapshot applies when it is no older than the one shown, or
		// when it is below what the client knew of its own store history
		// when it was sent, which only a replaced store answers.
		if !applies {
			return
		}
		// A snapshot sets the cursor to its own sequence, unless it was sent
		// before the latest resynchronization, which leaves the cursor where
		// that put it.
		want := map[bool]int64{true: snapshot.Sequence, false: before}[current]
		if r.m.sequence != want {
			r.t.Fatalf("seed %d: the snapshot at %d that applied left the cursor at %d, want %d\n%s", r.seed, snapshot.Sequence, r.m.sequence, want, strings.Join(r.log, "\n"))
		}
		for _, list := range settledLists {
			if kept[list] {
				continue
			}
			r.replacedAt[list] = storePosition{readAt.history, snapshot.Sequence}
			if list != pieceResults || installs {
				r.stale[list], r.readAt[list] = false, readAt
			}
		}
		clear(r.staleRoutines)
		return
	}
	// A read of a view writes nothing a snapshot carries.
	if lists := listsWritten(msg.command); msg.command != "open-view" && len(lists) > 0 {
		r.writes = append(r.writes, listWrite{lists: lists, history: readAt.history})
	}
	for _, list := range listsWritten(msg.command) {
		older := readAt.before(r.replacedAt[list])
		switch {
		case msg.command == "routine-inspect":
			r.staleRoutines[p.about] = older
		case older:
			r.stale[list] = true
		default:
			r.stale[list] = false
			if list == pieceRoutines {
				clear(r.staleRoutines)
			}
		}
		if msg.command != "routine-inspect" {
			r.readAt[list] = readAt
		}
	}
}

// reopen is review 18's extension of a settled run: Results opened twice,
// the second list rejected, then the first delivered, and settled again.
func (r *settleRun) reopen() {
	r.openResults()
	r.openResults()
	r.release(r.held("list-results", true), &protocol.Rejection{Message: "database is locked"})
	r.reopened++
	r.settle(func(int) int { return 0 })
}

// settle answers everything held, in the order pick chooses, then takes
// four polls from the client's own cursor, answering what each sends, the
// host accepting every request, so a confirmation still owed applies. A
// client told of a store it never applied a snapshot of, whose snapshot
// sent once told of it failed with nothing asking again (lostIn), is
// refreshed with Ctrl+R, the operator's remedy for a failed read, and
// settled again; nothing skips the comparison with the host's lists.
func (r *settleRun) settle(pick func(n int) int) {
	for len(r.pending) > 0 {
		r.release(pick(len(r.pending)), nil)
	}
	for range 4 {
		r.step("a cursor poll", r.poll(), "")
		for len(r.pending) > 0 {
			r.release(0, nil)
		}
	}
	if r.seen != r.h.history && r.toldIn == r.h.history && r.lostIn == r.h.history {
		r.refreshed++
		r.step("the operator refreshes", r.deliver(ctrlKey('r')), "")
		for len(r.pending) > 0 {
			r.release(0, nil)
		}
	}
}

// differences is how what the client shows differs from the host: with no
// read outstanding, the client is at the host's sequence, its choice of
// results and marker are the operator's, its results are the projection
// recorded as applied, rows, source and truncation, from the chosen source
// unless marked, and both surfaces head them as derived here from that
// projection and the marker, with no other heading or marker; and unless
// it never applied a snapshot of the host's current store (settleRun), its
// connection rows and each list but the stale ones are a host snapshot's.
// Unless marked, the results are then the host's evaluation of the chosen
// view, untruncated, from that view at its revision and with its filter,
// or, with the newest results chosen, the snapshot's results, truncated as
// it is.
func (r *settleRun) differences() string {
	if r.m.reads.inFlight || slices.Contains(r.m.reads.wanted[:], true) || r.m.choice.out > 0 || r.m.choice.wanted {
		return fmt.Sprintf("reads are outstanding after settling (reads %+v, choice %+v)", r.m.reads, r.m.choice)
	}
	want := r.h.snapshot()
	var out []string
	if r.m.sequence != want.Sequence {
		out = append(out, fmt.Sprintf("the client is at %d, the host at %d", r.m.sequence, want.Sequence))
	}
	if r.m.choice.name != r.view || r.m.choice.stale != r.marked {
		out = append(out, fmt.Sprintf("the client's choice of results is %q, marked %t; the operator chose %q, marked %t", r.m.choice.name, r.m.choice.stale, r.view, r.marked))
	}
	shown := r.shown
	if fmt.Sprint(sortedResults(r.m.results)) != fmt.Sprint(sortedResults(shown.rows)) || fmt.Sprint(r.m.resultsFrom) != fmt.Sprint(shown.from) || r.m.resultsTruncated != shown.truncated {
		out = append(out, fmt.Sprintf("the results are %v from %+v, truncated %t; the projection applied last is %v from %+v, truncated %t", sortedResults(r.m.results), r.m.resultsFrom, r.m.resultsTruncated, sortedResults(shown.rows), shown.from, shown.truncated))
	}
	if !r.marked && sourceName(shown.from) != r.view {
		out = append(out, fmt.Sprintf("the results come from %+v, unmarked; the operator chose %q", shown.from, r.view))
	}
	out = append(out, r.rendered()...)
	if r.confirm || r.m.reads.confirm {
		out = append(out, fmt.Sprintf("a confirmation is still owed after settling (harness %t, client %t)", r.confirm, r.m.reads.confirm))
	}
	if r.pickedResult != 0 && r.m.selectedResultID != r.pickedResult {
		out = append(out, fmt.Sprintf("the operator selected result %d, still shown; the client selects %d", r.pickedResult, r.m.selectedResultID))
	}
	if r.pickedTask != 0 && r.m.selectedTaskID != r.pickedTask {
		out = append(out, fmt.Sprintf("the operator selected task %d, still shown; the client selects %d", r.pickedTask, r.m.selectedTaskID))
	}
	// The operator's intent, from the harness's own record of the operator's
	// acts and the host, whatever the client's rule: the operator's latest
	// choice was a view whose open the host answered with success, and the
	// host has saved the view ever since it read that, so the view is
	// chosen, showing rows of it, unmarked unless the latest read of it
	// failed other than as not saved, and those rows are the host's unless
	// nothing told the client of its store. A view the host does not save
	// is not chosen, unless the latest read of it so failed and the rows are
	// marked, or nothing told the client of its store.
	failed := func(view string) bool { return r.lastRead[view].failed && r.m.choice.stale }
	opened := r.opened != "" && r.opened == r.chosen && r.lost[r.opened] == r.openedLost
	if view := r.opened; opened {
		r.operatorOpens++
		if r.m.choice.name != view || r.m.resultsFrom == nil || r.m.resultsFrom.Name != view || r.m.choice.stale && !failed(view) {
			out = append(out, fmt.Sprintf("the operator's open of the %s view succeeded and the host still saves it; the client chose %q, marked %t, showing rows from %+v", view, r.m.choice.name, r.m.choice.stale, r.m.resultsFrom))
		}
	}
	if r.seen != r.h.history && r.toldIn != r.h.history {
		return strings.Join(out, "\n")
	}
	if view := r.opened; opened && !r.m.choice.stale && fmt.Sprint(sortedResults(r.m.results)) != fmt.Sprint(sortedResults(r.h.viewed(view))) {
		out = append(out, fmt.Sprintf("the operator's open of the %s view succeeded and the host still saves it; the client shows %v, where the view shows %v", view, sortedResults(r.m.results), sortedResults(r.h.viewed(view))))
	}
	if view := r.m.choice.name; view != "" && !failed(view) {
		if _, saved := r.h.saved(view); !saved {
			out = append(out, fmt.Sprintf("the client chose the %s view, marked %t, which the host does not save", view, r.m.choice.stale))
		}
	}
	if r.seen != r.h.history {
		out = append(out, fmt.Sprintf("told of store %d, the client never applied a snapshot of it", r.h.history))
	}
	host := shownBy(want)
	if fmt.Sprint(r.m.connections) != fmt.Sprint(want.Connections) {
		out = append(out, fmt.Sprintf("connections: client %v, host %v", r.m.connections, want.Connections))
	}
	for _, p := range settledLists {
		shownList, hosted := shownList(r.m, p), shownList(host, p)
		switch {
		case p == pieceResults && r.marked:
			continue
		case p == pieceResults && r.view != "":
			saved, _ := r.h.saved(r.view)
			hosted = fmt.Sprint(sortedResults(r.h.viewed(r.view)))
			if from := shown.from; from == nil || from.Name != saved.Name || from.KindFilter != saved.KindFilter || from.Revision != saved.Revision || shown.truncated {
				out = append(out, fmt.Sprintf("the results come from %+v, truncated %t; the host's view is %+v", from, shown.truncated, saved))
			}
			r.views++
		case p == pieceResults:
			if r.stale[p] {
				continue
			}
			if shown.truncated != want.ResultsTruncated {
				out = append(out, fmt.Sprintf("results truncated: client %t, host %t", shown.truncated, want.ResultsTruncated))
			}
		case r.stale[p]:
			continue
		case p == pieceRoutines:
			drop := func(routines []store.RoutineView) []store.RoutineView {
				return slices.DeleteFunc(slices.Clone(routines), func(view store.RoutineView) bool { return r.staleRoutines[view.Routine.RoutineID] })
			}
			shownList, hosted = fmt.Sprint(sortedRoutines(drop(r.m.routines))), fmt.Sprint(sortedRoutines(drop(host.routines)))
		}
		if shownList != hosted {
			out = append(out, fmt.Sprintf("%s: client %s, host %s", listNames[p], shownList, hosted))
		}
	}
	return strings.Join(out, "\n")
}

// The results heading and the marker, as the harness expects them: a view's
// rows are headed by its name, revision and filter, and rows not of the
// chosen source after a failed read of it are marked.
const settleMarker = "Chosen results not read · rows as last read · Ctrl+R reads them again"

var (
	settleHeading = regexp.MustCompile(`^View .* \(revision -?\d+\) · filter `)
	settleRow     = regexp.MustCompile(`^(?:> |  )#(\d+) · `)
	threadRow     = regexp.MustCompile(`^Result (\d+) · `)
)

// rendered is how Thread and Results differ from what the recorded
// projection and marker show: Results opens with its title, the heading of
// the view the rows came from, the marker, the truncation and the empty
// line as they apply, then the rows; Thread shows the heading and the
// marker as they apply, one after the other, and a view's rows after them;
// neither shows another heading or marker.
func (r *settleRun) rendered() []string {
	var out []string
	shown, heading := r.shown, ""
	if from := shown.from; from != nil {
		heading = fmt.Sprintf("View %s (revision %d) · filter %s", from.Name, from.Revision, cmp.Or(from.KindFilter, "all"))
	}
	ids := func(rows []store.Result) string {
		var out []string
		for _, row := range rows {
			out = append(out, fmt.Sprint(row.ID))
		}
		slices.Sort(out)
		return fmt.Sprint(out)
	}
	expected := []string{"Results · Enter inspect · e export"}
	if heading != "" {
		expected = append(expected, heading)
	}
	if r.marked {
		expected = append(expected, settleMarker)
	}
	if shown.truncated {
		expected = append(expected, "Result projection is explicitly truncated; narrow history with a saved view")
	}
	if len(shown.rows) == 0 {
		expected = append(expected, "No results")
	}
	results := r.m.renderResults(r.m.width)
	var rows []string
	headings, markers := 0, 0
	for _, line := range results {
		if match := settleRow.FindStringSubmatch(line); match != nil {
			rows = append(rows, match[1])
		}
		if settleHeading.MatchString(line) {
			headings++
		}
		if line == settleMarker {
			markers++
		}
	}
	slices.Sort(rows)
	if len(results) < len(expected) || !slices.Equal(results[:len(expected)], expected) || fmt.Sprint(rows) != ids(shown.rows) || headings != map[bool]int{true: 1}[heading != ""] || markers != map[bool]int{true: 1}[r.marked] {
		out = append(out, fmt.Sprintf("Results shows, want %q then rows %s:\n%s", expected, ids(shown.rows), strings.Join(results, "\n")))
	}
	thread := r.m.renderThread(r.m.width)
	headingAt, markerAt := -1, -1
	headings, markers, rows = 0, 0, nil
	for i, line := range thread {
		switch {
		case settleHeading.MatchString(line):
			headings++
			if line == heading {
				headingAt = i
			}
		case line == settleMarker:
			markers++
			markerAt = i
		}
		if match := threadRow.FindStringSubmatch(line); match != nil && i > max(headingAt, markerAt) {
			rows = append(rows, match[1])
		} else if match != nil {
			rows = append(rows, "before the heading "+match[1])
		}
	}
	slices.Sort(rows)
	wantRows := "[]"
	if shown.from != nil {
		wantRows = ids(shown.rows)
	}
	if headings != map[bool]int{true: 1}[heading != ""] || heading != "" && headingAt < 0 || markers != map[bool]int{true: 1}[r.marked] || heading != "" && r.marked && markerAt != headingAt+1 || fmt.Sprint(rows) != wantRows {
		out = append(out, fmt.Sprintf("Thread shows %d headings (at %d), %d markers (at %d), rows %v; want heading %q, marked %t, rows %s:\n%s", headings, headingAt, markers, markerAt, rows, heading, r.marked, wantRows, strings.Join(thread, "\n")))
	}
	return out
}

// event runs one random event: a store change or replacement, an operator
// read or inspection, a saved view opened, inspected or evaluated, a
// refresh, a typed read, an inspection inside a waited snapshot's window
// followed by a change to that routine, a poll answered or refused, or the
// release of a held answer, some rejected or unable to reach the host.
func (r *settleRun) event(rng *rand.Rand) {
	rejected := &protocol.Rejection{Message: "database is locked"}
	transport := errors.New("connection refused")
	switch event := rng.IntN(25); {
	case event < 5:
		r.change(rng)
	case event < 7:
		// Half the time the open surface is read again, so two answers of
		// one kind can be held, read at different sequences.
		surface := []string{"Results", "Tasks", "Routines", "Connections", "Thread", "Views", "Memory", "Skills"}[rng.IntN(8)]
		if rng.IntN(2) == 0 && r.m.surface != "Connections" && r.m.surface != "Thread" {
			surface = r.m.surface
		}
		r.open(surface)
	case event == 7:
		r.openView([]string{"summaries", "notes"}[rng.IntN(2)])
	case event == 8:
		id := fmt.Sprint("rt_", rng.Int64N(r.h.next+1))
		if len(r.h.routines) > 0 && rng.IntN(3) > 0 {
			id = r.h.routines[rng.IntN(len(r.h.routines))].Routine.RoutineID
		}
		r.step("inspect "+id, r.typed("/routine-inspect "+id), id)
	case event == 9:
		if len(r.m.results) > 0 {
			r.m.selectedResultID = r.m.results[rng.IntN(len(r.m.results))].ID
			r.pickedResult = r.m.selectedResultID
			r.step("inspect a result", r.m.inspectSelectedResult, fmt.Sprint(r.m.selectedResultID))
		}
	case event == 10:
		if tasks := allBoardTasks(r.m.board); len(tasks) > 0 {
			r.m.selectedTaskID = tasks[rng.IntN(len(tasks))].ID
			r.m = r.m.reconcileSelections()
			r.pickedTask = r.m.selectedTaskID
			r.step("inspect a task", r.m.inspectSelectedTask, fmt.Sprint(r.m.selectedTaskID))
		}
	case event == 11:
		r.step("refresh", r.deliver(ctrlKey('r')), "")
	case event == 12:
		r.step("type /connections", r.typed("/connections"), "")
	case event == 13:
		r.step("type /projects", r.typed("/projects"), "")
	case event == 14:
		// The host reads the inspection when it is sent and the client
		// applies it at once, while the snapshot waits; then the store
		// changes that routine.
		if !r.m.reads.wanted[readSnapshot] || len(r.h.routines) == 0 {
			break
		}
		id := r.h.routines[rng.IntN(len(r.h.routines))].Routine.RoutineID
		readNow := r.readNow
		r.readNow = func(response) bool { return true }
		sent := len(r.pending)
		r.step("inspect "+id+" while a snapshot waits", r.typed("/routine-inspect "+id), id)
		r.readNow = readNow
		if len(r.pending) == sent {
			// The busy indicator refused it.
			break
		}
		r.release(r.held("routine-inspect", true), nil)
		r.h.sequence++
		r.h.next++
		r.log = append(r.log, r.h.changeRoutine(rng, id))
		r.windows++
	case event < 17:
		if rng.IntN(5) == 0 {
			r.step("a failed poll", r.deliver(refused), "")
		} else {
			r.step("an answered poll", r.poll(), "")
		}
	case event == 22:
		r.replace(rng)
	case event == 23:
		name := []string{"summaries", "notes"}[rng.IntN(2)]
		command := []string{"view-inspect", "view-evaluate"}[rng.IntN(2)]
		r.inspected++
		r.step(command+" "+name, r.typed("/"+command+" "+name), name)
	case event == 24:
		r.openResults()
	default:
		if len(r.pending) > 0 {
			outcome := []error{nil, nil, nil, nil, nil, nil, nil, nil, rejected, transport}[rng.IntN(10)]
			r.release(rng.IntN(len(r.pending)), outcome)
		}
	}
	if rng.IntN(8) == 0 {
		r.now = r.now.Add(idleRefreshInterval)
	}
}

// settleSeeds is how many schedules TestSeededSchedulesSettleOnTheHostsLists
// runs, and settleEvents how many events each has.
//
// seedChunks is how many parallel subtests the seeded tests split their
// seeds into, each taking every seedChunks-th seed.
const (
	seedChunks   = 4
	settleSeeds  = 120
	settleEvents = 70
)

// newSeededRun is seed's run: half the seeds hold at most six results in a
// list, a view or a snapshot, so the operator's Results lists and views are
// refused over the limit and snapshots are truncated, and a quarter fail
// every read of the view the client sends on its own, alternately rejected
// and timed out.
func newSeededRun(t *testing.T, seed uint64, rng *rand.Rand) *settleRun {
	h := settleHost()
	if seed%2 == 0 {
		h.limit = 6
	}
	r := newSettleRun(t, h, func(response) bool { return rng.IntN(2) == 0 })
	r.seed, r.failViews = seed, seed%4 == 1
	r.failure = []error{&protocol.Rejection{Message: "database is locked"}, errors.New("context deadline exceeded")}[seed/4%2]
	return r
}

// Over seeded schedules of store changes to every list a snapshot carries,
// saved views revised by another writer to show the other kind, store
// replacements at a sequence no higher than the old one's that a poll
// finds out about only as store.Updates does, some without a view the
// operator opens, the operator's surface reads, Results opened, typed
// routine inspections, result and task inspections, two saved views
// opened, inspected and evaluated, typed project and connection lists,
// refreshes, inspections inside a waited snapshot's window followed by a
// change to the routine, polls that succeed or fail, and every answer held
// and released in any order, some rejected or unable to reach the host,
// each read by the host when it is sent or when it is delivered, with the
// store's result limit scaled down for half the seeds and every read of
// the view the client sends on its own failing for a quarter: once
// everything is answered and four polls from the client's own cursor have
// taken what snapshots they ask for, the client is at the host's sequence
// and shows what a snapshot of the host at that sequence shows, list by
// list, compared as sets: results, tasks and their groups, routines and
// their states, provider questions and their states, saved views, memory,
// skills, projects, and connection rows. The results show the operator's
// latest choice, under the heading of their source on both surfaces: the
// host's evaluation of the chosen view now, untruncated, from that view at
// its revision and with its filter, or, with the newest results chosen,
// the snapshot's results and truncation from no view; a failed latest read
// of the chosen view is marked, and only then may the rows be the last
// read's. What settleRun lists is not compared. It checks no order,
// selection or rendering beyond the results' heading.
func TestSeededSchedulesSettleOnTheHostsLists(t *testing.T) {
	t.Parallel()
	var waited, losses, windows, readAtSend, excluded, seedsExcluding, routinesExcluded, replacements, views, reread, unseen, refreshed, hidden, marked, backwards, confirmed, told, inspected, failed, refusedLists, reopened int
	var mu sync.Mutex
	merge := func(c [21]int) {
		mu.Lock()
		defer mu.Unlock()
		for i, total := range []*int{&waited, &losses, &windows, &readAtSend, &excluded, &seedsExcluding, &routinesExcluded, &replacements, &views, &reread, &unseen, &refreshed, &hidden, &marked, &backwards, &confirmed, &told, &inspected, &failed, &refusedLists, &reopened} {
			*total += c[i]
		}
	}
	// The seeds run in parallel chunks, each counting on its own.
	t.Run("Seeds", func(t *testing.T) {
		for chunk := range uint64(seedChunks) {
			t.Run(fmt.Sprint(chunk), func(t *testing.T) {
				t.Parallel()
				var waited, losses, windows, readAtSend, excluded, seedsExcluding, routinesExcluded, replacements, views, reread, unseen, refreshed, hidden, marked, backwards, confirmed, told, inspected, failed, refusedLists, reopened int
				defer func() {
					merge([21]int{waited, losses, windows, readAtSend, excluded, seedsExcluding, routinesExcluded, replacements, views, reread, unseen, refreshed, hidden, marked, backwards, confirmed, told, inspected, failed, refusedLists, reopened})
				}()
				for seed := chunk; seed < settleSeeds; seed += seedChunks {
					rng := rand.New(rand.NewPCG(seed, 12))
					r := newSeededRun(t, seed, rng)
					for range settleEvents {
						r.event(rng)
					}
					r.settle(rng.IntN)
					if diff := r.differences(); diff != "" {
						t.Fatalf("seed %d: after settling:\n%s\nschedule:\n%s", seed, diff, strings.Join(r.log, "\n"))
					}
					if seed%3 == 0 {
						r.reopen()
						if diff := r.differences(); diff != "" {
							t.Fatalf("seed %d: after opening Results twice and settling:\n%s\nschedule:\n%s", seed, diff, strings.Join(r.log, "\n"))
						}
					}
					waited, losses, windows, readAtSend = waited+r.waited, losses+r.losses, windows+r.windows, readAtSend+r.readAtSend
					replacements, views, reread, backwards, confirmed = replacements+r.h.history, views+r.views, reread+r.reread, backwards+r.backwards, confirmed+r.confirmed
					inspected, failed, refusedLists, reopened, refreshed, hidden = inspected+r.inspected, failed+r.failed, refusedLists+r.refusedLists, reopened+r.reopened, refreshed+r.refreshed, hidden+r.hidden
					if r.seen != r.h.history && r.toldIn == r.h.history {
						told++
					} else if r.seen != r.h.history {
						unseen++
						continue
					}
					if r.marked {
						marked++
					}
					stale := len(r.staleRoutines)
					for _, p := range settledLists {
						if r.stale[p] && (p != pieceResults || r.view == "") {
							excluded++
							stale++
						}
					}
					routinesExcluded += len(r.staleRoutines)
					if stale > 0 {
						seedsExcluding++
					}
				}
			})
		}
	})
	t.Logf("%d seeds of %d events: %d answers to reads that waited; %d transport failures, %d inspections in a waited snapshot's window, %d requests read when sent, %d stores replaced, %d snapshots below what the client knew, %d Results lists refused, %d views inspected or evaluated, %d views read again, %d of them failed, %d seeds ending on a view compared with the host's; %d lists and %d routines in %d seeds not compared as stale; %d snapshots that owed one more, each sent before settling ended; %d seeds compared on a store the client was told of but never applied a snapshot of, all failing; %d seeds ending marked as last read; %d seeds whose host lists and connection rows were not compared, never having applied a snapshot of the current store and nothing having told them of it, or, %d times, a snapshot of a replaced store at or above what a poll told them having hidden the telling (their cursor, results, choice, marker and both surfaces were); %d seeds refreshed by the operator after a snapshot sent once a poll told of the store failed, then compared; and %d settled runs extended by opening Results twice", settleSeeds, settleEvents, waited, losses, windows, readAtSend, replacements, backwards, refusedLists, inspected, reread, failed, views, excluded, routinesExcluded, seedsExcluding, confirmed, told, marked, unseen, hidden, refreshed, reopened)
	if waited == 0 || losses == 0 || windows == 0 || replacements == 0 || backwards == 0 || reread == 0 || views == 0 || refusedLists == 0 || inspected == 0 || failed == 0 || marked == 0 || confirmed == 0 {
		t.Fatalf("the schedules never answered a read that waited (%d), lost the host (%d), inspected inside a waited snapshot's window (%d), replaced the store (%d), applied a snapshot below what the client knew (%d), read a view again (%d), ended on a view (%d), refused a Results list (%d), inspected a view (%d), failed a read of the view (%d), ended marked (%d), or applied a snapshot that owed one more (%d)", waited, losses, windows, replacements, backwards, reread, views, refusedLists, inspected, failed, marked, confirmed)
	}
}

// Review 13 finding P2 1's schedule through the settle test's harness: an
// answer read before a store change and delivered between the send and the
// answer of a snapshot that waited is not excluded as stale, since no
// snapshot applied before it, so the harness requires the client to end
// showing the change.
func TestTheSettleHarnessComparesAnAnswerDeliveredBeforeAWaitedSnapshot(t *testing.T) {
	h := settleHost()
	h.next, h.results = 1, []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}
	first := true
	r := newSettleRun(t, h, func(req response) bool {
		read := first && req.command == "list-results"
		first = first && !read
		return read
	})
	r.release(r.held("snapshot", false), nil)
	r.open("Results")
	r.open("Connections")
	r.release(r.held("list-provider-questions", false), nil)
	h.sequence, h.next, h.results = 2, 2, append([]store.Result{{ID: 2, Kind: "note", Content: "result 2"}}, h.results...)
	r.log = append(r.log, "a result created")
	r.step("an answered poll", r.poll(), "")
	r.open("Results")
	r.release(r.held("list-results", true), nil)
	r.release(r.held("list-connections", false), nil)
	r.release(r.held("list-results", false), nil)
	r.release(r.held("snapshot", false), nil)
	r.settle(func(int) int { return 0 })
	if r.stale[pieceResults] {
		t.Fatalf("the harness excluded the results as stale\n%s", strings.Join(r.log, "\n"))
	}
	if diff := r.differences(); diff != "" {
		t.Fatalf("after settling:\n%s\nschedule:\n%s", diff, strings.Join(r.log, "\n"))
	}
}

// Review 14 finding P2's seven steps through the settle test's harness,
// for Results, Tasks, and a routine inspection over a fresh Routines list:
// the old answer, delivered after the snapshot that first showed the
// change, is excluded as stale only until the waited snapshot applies,
// whatever that snapshot leaves shown, so the harness requires the client
// to end showing the change.
func TestTheSettleHarnessComparesAListAfterAWaitedSnapshotApplies(t *testing.T) {
	for _, kind := range []struct {
		name, open, old, fresh string
		change                 func(h *storeHost)
	}{
		{"Results", "Results", "list-results", "list-results", func(h *storeHost) {
			h.results = append([]store.Result{{ID: 2, Kind: "note", Content: "result 2"}}, h.results...)
		}},
		{"Tasks", "Tasks", "board", "board", func(h *storeHost) {
			h.tasks = append(slices.Clone(h.tasks), store.WorkTask{ID: 2, Title: "task 2", Lifecycle: "open", Group: store.GroupWaiting})
		}},
		{"Routines", "Routines", "routine-inspect", "routine-list", func(h *storeHost) {
			h.routines = []store.RoutineView{routineView("rt_0", "paused")}
		}},
	} {
		t.Run(kind.name, func(t *testing.T) {
			h := settleHost()
			h.next, h.results = 1, []store.Result{{ID: 1, Kind: "note", Content: "result 1"}}
			h.tasks = []store.WorkTask{{ID: 1, Title: "task 1", Lifecycle: "open", Group: store.GroupWaiting}}
			first := true
			r := newSettleRun(t, h, func(req response) bool {
				read := first && req.command == kind.old
				first = first && !read
				return read
			})
			r.release(r.held("snapshot", false), nil)
			// 1. Open the surface, or inspect the routine, read at 1, and
			// hold the answer.
			if kind.name == "Routines" {
				r.step("inspect rt_0", r.typed("/routine-inspect rt_0"), "rt_0")
			} else {
				r.open(kind.open)
			}
			// 2. The store changes; the poll's snapshot shows it.
			h.sequence, h.next = 2, 2
			kind.change(h)
			r.log = append(r.log, "the store changed")
			r.step("an answered poll", r.poll(), "")
			r.release(r.held("snapshot", false), nil)
			// 3. Open Connections, answer its provider questions, hold its
			// list. 4. Open Thread, whose snapshot waits. 5. Read the
			// surface again.
			r.open("Connections")
			r.release(r.held("list-provider-questions", false), nil)
			r.open("Thread")
			r.open(kind.open)
			r.release(r.held(kind.fresh, true), nil)
			// 6. Release the list, so the snapshot is sent; deliver the
			// old answer, then the snapshot's. 7. Settle.
			r.release(r.held("list-connections", false), nil)
			r.release(r.held(kind.old, false), nil)
			r.release(r.held("snapshot", false), nil)
			r.settle(func(int) int { return 0 })
			for _, list := range settledLists {
				if r.stale[list] {
					t.Fatalf("the harness excluded the %s as stale\n%s", listNames[list], strings.Join(r.log, "\n"))
				}
			}
			if diff := r.differences(); diff != "" {
				t.Fatalf("after settling:\n%s\nschedule:\n%s", diff, strings.Join(r.log, "\n"))
			}
		})
	}
}

// Seed 1947's schedule, reduced: a snapshot the host read before a result
// was created lands after the Results list that shows it, and the snapshot
// a poll asked for meanwhile waited for the slot behind it. The first
// snapshot leaves the list, which the host may have read after it, and the
// waited snapshot, sent after both, replaces everything, so the new result
// shows throughout and the cursor reaches it.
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
	if m.sequence != 1 || len(m.results) != 2 || !m.reads.confirm {
		t.Fatalf("setup: the first snapshot shows sequence %d results %v confirming %t", m.sequence, sortedResults(m.results), m.reads.confirm)
	}
	// Ctrl+R asked for the connection list too, which goes first.
	cmd = deliver(h.answer(send(cmd, "list-connections"), ""))
	waited := send(cmd, "snapshot")
	if m.sequence != 1 || len(m.results) != 2 {
		t.Fatalf("setup: the first snapshot shows sequence %d results %v", m.sequence, sortedResults(m.results))
	}
	deliver(h.answer(waited, ""))
	if got := sortedResults(m.results); m.sequence != 2 || !slices.Equal(got, sortedResults(h.results)) || m.reads.confirm {
		t.Fatalf("the snapshot that waited shows sequence %d results %v; the host at 2 holds %v", m.sequence, got, sortedResults(h.results))
	}
}

// A Results list sent before a snapshot and delivered after it, while a
// later snapshot waits, was read at the position it was sent at, below the
// cursor the first snapshot set. The waited snapshot replaces
// it, so the client shows the host's results at the waited snapshot's
// sequence, and no poll takes another snapshot; the cursor never moves
// back.
func TestAWaitedSnapshotReplacesAListOlderThanTheCursor(t *testing.T) {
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
	if len(m.results) != 1 {
		t.Fatalf("setup: the late list shows results %v", sortedResults(m.results))
	}
	if deliver(h.answer(waited, "")); m.sequence != 3 || !slices.Equal(sortedResults(m.results), sortedResults(h.results)) {
		t.Fatalf("the snapshot that waited left sequence %d results %v; want the host's at 3", m.sequence, sortedResults(m.results))
	}
	if sent := deliver(h.poll(m)); len(sent) != 0 || m.sequence != 3 {
		t.Fatalf("the next poll sent %d requests at sequence %d", len(sent), m.sequence)
	}
}

// A routine inspection sent before a Routines list and delivered after it is
// applied over that list while a snapshot waits. The inspection is known to
// include only the position it was sent at, below the snapshot's, so the
// snapshot replaces the list with its own, showing the host's routines at
// once, and no poll takes another snapshot.
func TestAWaitedSnapshotReplacesAListWithAnOlderItem(t *testing.T) {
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
	if deliver(h.answer(waited, "")); m.sequence != 3 || routineStates(m) != "rt_a=paused rt_b=active" {
		t.Fatalf("the snapshot that waited left sequence %d routines %q; want the host's at 3", m.sequence, routineStates(m))
	}
	if sent := deliver(h.poll(m)); len(sent) != 0 || m.sequence != 3 {
		t.Fatalf("the next poll sent %d requests at sequence %d", len(sent), m.sequence)
	}
}
