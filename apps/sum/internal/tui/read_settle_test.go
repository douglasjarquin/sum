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
}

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
// carried. As store.Snapshot does, it carries the newest 100 results and
// says when there are more.
func (h *storeHost) snapshot() *store.Snapshot {
	results := slices.Clone(h.results)
	slices.SortFunc(results, func(a, b store.Result) int { return cmp.Compare(b.ID, a.ID) })
	truncated := len(results) > 100
	if truncated {
		results = results[:100]
	}
	return &store.Snapshot{Sequence: h.sequence, Connections: slices.Clone(h.rows), Results: results, ResultsTruncated: truncated, Board: h.board(), Routines: slices.Clone(h.routines), ProviderQuestions: slices.Clone(h.questions), Views: slices.Clone(h.views), Memory: slices.Clone(h.memory), SkillSources: slices.Clone(h.skills), Projects: slices.Clone(h.projects)}
}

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
		// As store.ListResults, more than 100 results are refused.
		if len(h.results) > 100 {
			req.err = &protocol.Rejection{Message: "result projection exceeds 100 results; narrow it with a view"}
		} else {
			req.value.Results = slices.Clone(h.results)
		}
	case "open-view":
		name := cmp.Or(subject, "summaries")
		view, ok := h.saved(name)
		switch shown := h.viewed(name); {
		case !ok:
			req.err = &protocol.Rejection{Message: "sql: no rows in result set"}
		case len(shown) > 100:
			req.err = &protocol.Rejection{Message: "view exceeds 100 results; narrow the filter"}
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
// sent, at store position readAt.
type held struct {
	req    response
	about  string
	read   *response
	readAt storePosition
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
// It also records which results the operator last chose: a saved view whose
// open-view answer the client applied, until a Results list the client
// applied or a snapshot that applied without that view; and three things
// the settle test does not compare (differences):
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
//     excluded by that snapshot.
//   - A list a waited snapshot kept, as known to include its sequence,
//     though the host read it before that snapshot: from an earlier store,
//     or earlier in the same one. In one store a kept list is read at the
//     snapshot's very sequence, since the client knew that sequence when it
//     sent the list and the host read the snapshot after it. So the client
//     learned that sequence from a store since replaced, which a snapshot
//     at that same sequence cannot reveal (one below it does): the
//     equal-sequence replacement main cannot see either, and main, which
//     sent its snapshot when asked, can apply such a list over it too. It
//     stays excluded as a stale list does.
//   - Everything but the cursor once the client never applied, as of its
//     own store history, a snapshot the host read from its current store:
//     a store replaced at the client's own sequence reports nothing to its
//     polls, nor to main's, and neither does a new store at 0 after a
//     rejected resynchronization snapshot.
//   - The results while the client's latest read of the view they show was
//     rejected: it shows the error and keeps the rows until the next
//     snapshot that applies reads the view again.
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
	// at, and equal counts the lists excluded as kept across a replacement
	// at the client's own sequence.
	readAt map[piece]storePosition
	equal  int
	// view is the saved view the operator last chose as the results, or
	// none; rejected is set while the client's latest read of it again
	// was rejected. views counts the seeds whose results were compared
	// with that view's, and rereads the views the client read again.
	view          string
	rejected      bool
	views, reread int
	// seen is the store history of the last snapshot the client applied
	// in its own current history.
	seen int
	// waited counts answers to reads that waited; kept and replaced count
	// the lists written whole while a snapshot waited that it applied over
	// without and with replacing them; losses counts transport failures,
	// windows inspections inside a waited snapshot's window followed by a
	// change to the routine, readAtSend requests the host read when sent,
	// and backwards snapshots below what the client knew when it sent them.
	waited, kept, replaced, losses, windows, readAtSend, backwards int
}

// newSettleRun is a run against h whose client has applied h's snapshot.
func newSettleRun(t *testing.T, h *storeHost, readNow func(req response) bool) *settleRun {
	r := &settleRun{t: t, h: h, now: time.Unix(1_800_000_000, 0), readNow: readNow, replacedAt: map[piece]storePosition{}, stale: map[piece]bool{}, staleRoutines: map[string]bool{}, readAt: map[piece]storePosition{}}
	r.m = readsClient()
	r.m.socket, r.m.width = "", 100
	r.m.clock = func() time.Time { return r.now }
	r.m.selectedConnectionID = "cn_a"
	r.step("start", r.m.snapshot, "")
	return r
}

// settleHost is a host at sequence 1 with one connection, one routine, the
// summaries and notes views, and an empty list of every other kind a
// snapshot carries.
func settleHost() *storeHost {
	return &storeHost{sequence: 1, rows: []store.Connection{row("cn_a", "ae_1", "active", "ready")}, routines: []store.RoutineView{routineView("rt_0", "active")}, results: []store.Result{}, questions: []store.ProviderQuestion{}, views: openable(), memory: []store.Memory{}, skills: []store.SkillSource{}, projects: []store.Project{}}
}

// step runs do, logged as name, and holds every request the client sends in
// reply.
func (r *settleRun) step(name string, do func() (model, tea.Cmd), about string) {
	r.log = append(r.log, name)
	var cmd tea.Cmd
	r.m, cmd = do()
	for _, req := range sentBy(cmd) {
		p := held{req: req, about: about}
		if req.reread {
			// The client reads again the view whose rows it shows.
			p.about = r.m.resultsView.name
			r.reread++
		}
		if r.readNow(req) {
			read := r.h.answer(req, p.about)
			p.read, p.readAt = &read, r.h.position()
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

// poll delivers the host's answer to a poll from the client's cursor.
func (r *settleRun) poll() func() (model, tea.Cmd) {
	return r.deliver(r.h.poll(r.m))
}

// typed submits text from the composer.
func (r *settleRun) typed(text string) func() (model, tea.Cmd) {
	return func() (model, tea.Cmd) { return typeCommand(r.t, r.m, text) }
}

// change makes one store change and logs it.
func (r *settleRun) change(rng *rand.Rand) { r.log = append(r.log, r.h.change(rng)) }

// replace replaces the store with one at a sequence no higher than the
// old one's, holding what up to three more changes made of the old one's
// lists, sometimes without one of the two views the operator opens, and
// with every update up to that sequence or only the last; and logs it.
func (r *settleRun) replace(rng *rand.Rand) {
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
// in place of the host's answer if it is set.
func (r *settleRun) release(i int, outcome error) {
	p := r.pending[i]
	r.pending = slices.Delete(r.pending, i, i+1)
	answer, readAt := p.read, p.readAt
	name := "the answer to " + p.req.command
	if p.req.reread {
		name = "the answer to the client's own open-view"
	}
	if answer == nil {
		read := r.h.answer(p.req, p.about)
		answer, readAt = &read, r.h.position()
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
	answers := p.req.readToken != 0 && p.req.readToken == r.m.reads.token && r.m.reads.inFlight
	// writtenWhile are the lists written whole, by anything but a
	// snapshot, while the read answered waited for the slot, and keeping
	// those the client keeps of them.
	var writtenWhile []piece
	var keeping pieces
	if answers && r.m.reads.inFlightAsked < r.m.reads.inFlightSent {
		r.waited++
		waited := r.m.written.between(r.m.reads.inFlightAsked, r.m.reads.inFlightSent)
		for _, list := range settledLists {
			if last := lastWhole(waited, list); last >= 0 && !waited[last].slot {
				writtenWhile = append(writtenWhile, list)
			}
		}
		keeping = r.m.kept(msg, r.m.reads.inFlightAsked, r.m.reads.inFlightSent).pieces
	}
	if msg.err != nil && rejectionOf(msg.err) == nil {
		r.losses++
	}
	before, history, results := r.m.sequence, r.m.history, r.m.written.wholeAt[pieceResults]
	r.step(name, r.deliver(msg), "")
	wrote := r.m.written.wholeAt[pieceResults] != results
	if p.req.reread {
		r.rejected = rejectionOf(msg.err) != nil || r.rejected && !wrote
	}
	if msg.err != nil {
		return
	}
	switch {
	case msg.command == "open-view" && !wrote:
		// The client's own read again, which replaces nothing once
		// something else wrote the results after it was sent.
		return
	case msg.command == "open-view" && !p.req.reread:
		r.view, r.rejected = msg.value.View.Name, false
	case msg.command == "list-results":
		r.view, r.rejected = "", false
	}
	if snapshot := msg.value.Snapshot; snapshot != nil {
		// A snapshot applies when it is no older than the one shown, or
		// when it is below what the client knew of its own store history
		// when it was sent, which only a replaced store answers.
		current := msg.history == history
		backwards := current && snapshot.Sequence < msg.known
		if !answers || snapshot.Sequence < before && !backwards {
			return
		}
		if backwards {
			r.backwards++
		}
		// A snapshot sent before the latest resynchronization leaves the
		// cursor where the resynchronization put it.
		if want := map[bool]int64{true: snapshot.Sequence, false: before}[current]; r.m.sequence != want {
			r.t.Fatalf("the snapshot at %d that applied left the cursor at %d, want %d\n%s", snapshot.Sequence, r.m.sequence, want, strings.Join(r.log, "\n"))
		}
		if current {
			r.seen = readAt.history
		}
		if r.view != "" && !slices.ContainsFunc(snapshot.Views, func(view store.View) bool { return view.Name == r.view }) {
			r.view, r.rejected = "", false
		}
		for _, list := range writtenWhile {
			if keeping.has(list) {
				r.kept++
			} else {
				r.replaced++
			}
		}
		for _, list := range settledLists {
			r.replacedAt[list] = storePosition{readAt.history, snapshot.Sequence}
			switch {
			case keeping.has(list) && r.readAt[list].before(r.replacedAt[list]):
				r.stale[list] = true
				r.equal++
			case !keeping.has(list) && (list != pieceResults || wrote):
				r.stale[list], r.readAt[list] = false, readAt
			}
		}
		clear(r.staleRoutines)
		return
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

// settle answers everything held, in the order pick chooses, then takes
// four polls from the client's own cursor, answering what each sends.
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
}

// differences is how what the client shows differs from the host: with no
// read outstanding, the client is at the host's sequence, and unless it
// never applied a snapshot of the host's current store (settleRun), its
// connection rows and each list but the stale ones are a host snapshot's.
// The results are the host's evaluation of the saved view the operator
// last chose as the results, untruncated, with that view's name, filter
// and revision shown, or, with no such view, the snapshot's results,
// truncated as it is; they are not compared while the client's latest read
// of the view again was rejected.
func (r *settleRun) differences() string {
	if r.m.reads.inFlight || slices.Contains(r.m.reads.wanted[:], true) || r.m.resultsView.reading || r.m.resultsView.wanted {
		return fmt.Sprintf("reads are outstanding after settling (reads %+v, view %+v)", r.m.reads, r.m.resultsView)
	}
	want := r.h.snapshot()
	var out []string
	if r.m.sequence != want.Sequence {
		out = append(out, fmt.Sprintf("the client is at %d, the host at %d", r.m.sequence, want.Sequence))
	}
	if r.seen != r.h.history {
		return strings.Join(out, "\n")
	}
	host := shownBy(want)
	if fmt.Sprint(r.m.connections) != fmt.Sprint(want.Connections) {
		out = append(out, fmt.Sprintf("connections: client %v, host %v", r.m.connections, want.Connections))
	}
	for _, p := range settledLists {
		if r.stale[p] || p == pieceResults && r.rejected {
			continue
		}
		shown, hosted := shownList(r.m, p), shownList(host, p)
		switch p {
		case pieceResults:
			truncated := want.ResultsTruncated
			if r.m.resultsView.name != r.view {
				out = append(out, fmt.Sprintf("the results show view %q, the operator chose %q", r.m.resultsView.name, r.view))
			}
			if r.view != "" {
				saved, _ := r.h.saved(r.view)
				hosted, truncated = fmt.Sprint(sortedResults(r.h.viewed(r.view))), false
				if r.m.view == nil || r.m.view.Name != saved.Name || r.m.view.KindFilter != saved.KindFilter || r.m.view.Revision != saved.Revision {
					out = append(out, fmt.Sprintf("view shown %+v, host's %+v", r.m.view, saved))
				}
				r.views++
			}
			if r.m.resultsTruncated != truncated {
				out = append(out, fmt.Sprintf("results truncated: client %t, host %t", r.m.resultsTruncated, truncated))
			}
		case pieceRoutines:
			drop := func(routines []store.RoutineView) []store.RoutineView {
				return slices.DeleteFunc(slices.Clone(routines), func(view store.RoutineView) bool { return r.staleRoutines[view.Routine.RoutineID] })
			}
			shown, hosted = fmt.Sprint(sortedRoutines(drop(r.m.routines))), fmt.Sprint(sortedRoutines(drop(host.routines)))
		}
		if shown != hosted {
			out = append(out, fmt.Sprintf("%s: client %s, host %s", listNames[p], shown, hosted))
		}
	}
	return strings.Join(out, "\n")
}

// event runs one random event: a store change or replacement, an operator
// read or inspection, a refresh, a typed read, an inspection inside a
// waited snapshot's window followed by a change to that routine, a poll
// answered or refused, or the release of a held answer, some rejected or
// unable to reach the host.
func (r *settleRun) event(rng *rand.Rand) {
	rejected := &protocol.Rejection{Message: "database is locked"}
	transport := errors.New("connection refused")
	switch event := rng.IntN(23); {
	case event < 5:
		r.change(rng)
	case event < 7:
		// Half the time the open surface is read again, so two answers of
		// one kind can be held, read at different sequences.
		surface := []string{"Results", "Tasks", "Routines", "Connections", "Thread", "Views", "Memory", "Skills"}[rng.IntN(8)]
		if rng.IntN(2) == 0 && r.m.surface != "Connections" && r.m.surface != "Thread" {
			surface = r.m.surface
		}
		r.step("open "+surface, func() (model, tea.Cmd) { return r.m.gotoSurface(surface) }, "")
	case event == 7:
		name := []string{"summaries", "notes"}[rng.IntN(2)]
		r.step("open the "+name+" view", r.typed("/view-open "+name), name)
	case event == 8:
		id := fmt.Sprint("rt_", rng.Int64N(r.h.next+1))
		if len(r.h.routines) > 0 && rng.IntN(3) > 0 {
			id = r.h.routines[rng.IntN(len(r.h.routines))].Routine.RoutineID
		}
		r.step("inspect "+id, r.typed("/routine-inspect "+id), id)
	case event == 9:
		if len(r.m.results) > 0 {
			r.m.selectedResultID = r.m.results[rng.IntN(len(r.m.results))].ID
			r.step("inspect a result", r.m.inspectSelectedResult, fmt.Sprint(r.m.selectedResultID))
		}
	case event == 10:
		if tasks := allBoardTasks(r.m.board); len(tasks) > 0 {
			r.m.selectedTaskID = tasks[rng.IntN(len(tasks))].ID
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
const (
	settleSeeds  = 120
	settleEvents = 70
)

// Over seeded schedules of store changes to every list a snapshot carries,
// saved views revised by another writer to show the other kind, store
// replacements at a sequence no higher than the old one's that a poll
// finds out about only as store.Updates does, some without a view the
// operator opens, the operator's surface reads, typed routine inspections,
// result and task inspections, two saved views, typed project and
// connection lists, refreshes, inspections inside a waited snapshot's
// window followed by a change to the routine, polls that succeed or fail,
// and every answer held and released in any order, some rejected or unable
// to reach the host, each read by the host when it is sent or when it is
// delivered: once everything is answered and four polls from the client's
// own cursor have taken what snapshots they ask for, the client is at the
// host's sequence and shows what a snapshot of the host at that sequence
// shows, list by list, compared as sets: results, tasks and their groups,
// routines and their states, provider questions and their states, saved
// views, memory, skills, projects, and connection rows. While the operator's
// latest choice of results is a saved view the host still has, the results
// are the host's evaluation of that view now, untruncated, under that
// view's name, filter and revision; otherwise they are the snapshot's
// results and its truncation. What settleRun lists is not compared: an
// older answer's list or routine, which main keeps too; everything but the
// cursor when no snapshot of the host's current store applied, which main
// cannot see either; and the results while the client's read of the view
// again was rejected. It checks no order, selection or rendering.
func TestSeededSchedulesSettleOnTheHostsLists(t *testing.T) {
	var waited, kept, replaced, losses, windows, readAtSend, excluded, seedsExcluding, routinesExcluded, replacements, views, reread, unseen, rejected, backwards, equal int
	for seed := range uint64(settleSeeds) {
		rng := rand.New(rand.NewPCG(seed, 12))
		r := newSettleRun(t, settleHost(), func(response) bool { return rng.IntN(2) == 0 })
		for range settleEvents {
			r.event(rng)
		}
		r.settle(rng.IntN)
		if diff := r.differences(); diff != "" {
			t.Fatalf("seed %d: after settling:\n%s\nschedule:\n%s", seed, diff, strings.Join(r.log, "\n"))
		}
		waited, kept, replaced, losses, windows, readAtSend = waited+r.waited, kept+r.kept, replaced+r.replaced, losses+r.losses, windows+r.windows, readAtSend+r.readAtSend
		replacements, views, reread, backwards, equal = replacements+r.h.history, views+r.views, reread+r.reread, backwards+r.backwards, equal+r.equal
		if r.seen != r.h.history {
			unseen++
			continue
		}
		if r.rejected {
			rejected++
		}
		stale := len(r.staleRoutines)
		for _, p := range settledLists {
			if r.stale[p] {
				excluded++
				stale++
			}
		}
		routinesExcluded += len(r.staleRoutines)
		if stale > 0 {
			seedsExcluding++
		}
	}
	t.Logf("%d seeds of %d events: %d answers to reads that waited, which kept %d lists written meanwhile and replaced %d; %d transport failures, %d inspections in a waited snapshot's window, %d requests read when sent, %d stores replaced, %d snapshots below what the client knew, %d views read again, %d seeds ending on a view compared with the host's; %d lists and %d routines in %d seeds not compared as stale (%d lists kept across a replacement at the client's own sequence), %d seeds not compared after a rejected read of the view again, and %d seeds compared only by cursor, never having applied a snapshot of the current store", settleSeeds, settleEvents, waited, kept, replaced, losses, windows, readAtSend, replacements, backwards, reread, views, excluded, routinesExcluded, seedsExcluding, equal, rejected, unseen)
	if waited == 0 || kept == 0 || replaced == 0 || losses == 0 || windows == 0 || replacements == 0 || backwards == 0 || reread == 0 || views == 0 {
		t.Fatalf("the schedules never answered a read that waited (%d), kept a list written meanwhile (%d), replaced one (%d), lost the host (%d), inspected inside a waited snapshot's window (%d), replaced the store (%d), applied a snapshot below what the client knew (%d), read a view again (%d), or ended on a view (%d)", waited, kept, replaced, losses, windows, replacements, backwards, reread, views)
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
	r.step("open Results", func() (model, tea.Cmd) { return r.m.gotoSurface("Results") }, "")
	r.step("open Connections", func() (model, tea.Cmd) { return r.m.gotoSurface("Connections") }, "")
	r.release(r.held("list-provider-questions", false), nil)
	h.sequence, h.next, h.results = 2, 2, append([]store.Result{{ID: 2, Kind: "note", Content: "result 2"}}, h.results...)
	r.log = append(r.log, "a result created")
	r.step("an answered poll", r.deliver(h.poll(r.m)), "")
	r.step("open Results", func() (model, tea.Cmd) { return r.m.gotoSurface("Results") }, "")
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
				r.step("open "+kind.open, func() (model, tea.Cmd) { return r.m.gotoSurface(kind.open) }, "")
			}
			// 2. The store changes; the poll's snapshot shows it.
			h.sequence, h.next = 2, 2
			kind.change(h)
			r.log = append(r.log, "the store changed")
			r.step("an answered poll", r.deliver(h.poll(r.m)), "")
			r.release(r.held("snapshot", false), nil)
			// 3. Open Connections, answer its provider questions, hold its
			// list. 4. Open Thread, whose snapshot waits. 5. Read the
			// surface again.
			r.step("open Connections", func() (model, tea.Cmd) { return r.m.gotoSurface("Connections") }, "")
			r.release(r.held("list-provider-questions", false), nil)
			r.step("open Thread", func() (model, tea.Cmd) { return r.m.gotoSurface("Thread") }, "")
			r.step("open "+kind.open, func() (model, tea.Cmd) { return r.m.gotoSurface(kind.open) }, "")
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

// A Results list sent before a snapshot and delivered after it, while a
// later snapshot waits, is known to include only the position it was sent
// at, below the cursor the first snapshot set. The waited snapshot replaces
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
