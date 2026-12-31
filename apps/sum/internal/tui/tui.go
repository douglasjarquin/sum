// Package tui provides an attachable terminal view of a Thread.
package tui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const lostSendNotice = "Unacknowledged host request found"

type response struct {
	value       protocol.Response
	err         error
	send        bool
	decision    bool
	interactive bool
	mutation    bool
	command     string
	// connectionID and attemptID name the connection and authorization
	// attempt the request was about, when it named them.
	connectionID string
	attemptID    string
	// readToken identifies the connection-state read this answers (see
	// sendRead); it is zero for every other request.
	readToken uint64
	// history and known are the model's when the request was sent. The host
	// reads the answer when it serves the request, which can be later: from
	// that store history at that sequence or later, or from a store that
	// replaced it (handleResponse).
	history uint64
	known   int64
	// losses is the model's count of lost hosts when the request was sent.
	losses uint64
	// operator is set for a request the operator made: any request but a
	// connection-state read or the provider questions reading the
	// Connections surface sends (surfaceRead), and a connection-state read
	// the operator typed (rule 8).
	operator bool
	// keep is the pieces applying this answer to a read that waited for
	// the slot leaves as they are (see kept).
	keep pieces
	// resultsRead numbers a read of results among those sent, name is the
	// saved view an open-view reads, and own marks the client's own read
	// of the chosen view (see results.go).
	resultsRead uint64
	name        string
	own         bool
}

// initialSnapshot asks Update for the first snapshot. Init cannot record a
// read as in flight, so it sends this instead of the read.
type initialSnapshot struct{}

type pollTick struct{}
type pollResponse struct {
	updates *store.Updates
	err     error
}

type attachFinishedMsg struct {
	err error
}

type replyTarget struct {
	kind                   string
	taskID                 int64
	decisionID             int64
	revision               int64
	targetRevision         int64
	questionID             string
	providerRequestID      string
	providerRequestVersion int64
	choice                 string
	requireOperation       bool
}

const (
	replyThread           = "thread"
	replyTask             = "task"
	replyTaskDecision     = "task-decision"
	replyMemoryDecision   = "memory-decision"
	replyProviderQuestion = "provider-question"
)

func threadReplyTarget() replyTarget { return replyTarget{kind: replyThread} }

func (target replyTarget) String() string {
	switch target.kind {
	case replyTask:
		return fmt.Sprintf("Task #%d", target.taskID)
	case replyTaskDecision:
		return fmt.Sprintf("Task #%d decision #%d (rev %d)", target.taskID, target.decisionID, target.revision)
	case replyMemoryDecision:
		return fmt.Sprintf("Decision #%d (rev %d)", target.decisionID, target.revision)
	case replyProviderQuestion:
		return fmt.Sprintf("Provider Question %s (v%d)", target.questionID, target.providerRequestVersion)
	default:
		return "Thread"
	}
}

type model struct {
	development, reloading  bool
	socket, space           string
	outbox                  string
	input                   textarea.Model
	surface                 string
	bodyFocus               bool
	paletteOpen             bool
	paletteQuery            string
	paletteIndex            int
	taskGroup               string
	messages                []store.Message
	attempts                []store.Attempt
	decisions               []store.Decision
	memory                  []store.Memory
	view                    *store.View
	results                 []store.Result
	resultsTruncated        bool
	skills                  []store.SkillSource
	projects                []store.Project
	connections             []store.Connection
	connectionGrants        []store.ConnectionGrant
	grantsFor               string
	questions               []store.ProviderQuestion
	routines                []store.RoutineView
	routine                 *store.RoutineView
	routinePreview          []store.RoutineFirePreview
	routineRun              *store.RoutineRunDetail
	board                   *store.Board
	task                    *store.WorkTask
	screen                  string
	skill                   *protocol.Skill
	memoryItem              *store.Memory
	resultInspection        *protocol.ResultInspection
	resultExport            *protocol.ResultExport
	views                   []store.View
	viewEvaluation          *store.ViewEvaluation
	servedSources           []store.ServedSource
	sequence                int64
	threadID                int64
	threadRevision          int64
	engineConfigured        bool
	pending                 *protocol.Request
	busy                    bool
	busyCommand             string
	notice                  string
	width                   int
	height                  int
	decisionPage            int
	scroll                  int
	help                    bool
	connected               bool
	everConnected           bool
	disconnectSeen          bool
	selectedTaskID          int64
	selectedDecisionID      int64
	selectedQuestionID      string
	selectedResultID        int64
	selectedRoutineID       string
	selectedViewName        string
	selectedViewRowKey      string
	selectedViewActionIndex int
	selectedMemoryKey       string
	selectedSkillName       string
	selectedConnectionID    string
	replyTarget             replyTarget
	activeProject           string
	skillEditRequested      bool
	detachedMutation        string
	pendingAuthorization    struct {
		attemptID string
		url       string
		expiresAt int64
	}
	// pendingIdentities are the identities hosted MCP sign-ins returned for
	// connections that did not name their member and workspace, one per
	// attempt, in the order they arrived. The host holds each one
	// separately, so each stays on screen until it is settled or the host's
	// hold on it ends.
	pendingIdentities []pendingIdentity
	// credentialStates holds the credential custody state an inspection
	// read for each connection. It describes only the row that inspection
	// returned, so a connection list or snapshot that replaces the rows
	// drops it (see applyConnections), and an inspection of another account
	// epoch than the one shown is not applied (see applyInspection).
	credentialStates map[string]string
	// reads tracks the connection-state reads (see reads.go), and clock
	// gives the time they are sent; nil means time.Now.
	reads connectionReads
	clock func() time.Time
	// written records writes of what an answer to a read that waited would
	// otherwise undo (see keepWritten).
	written written
	// history counts the resynchronizations: a store sequence is comparable
	// only with another from the same history, and a resynchronization
	// starts a new one. known is the highest sequence of this history a poll
	// reported or a snapshot read from it applied.
	history uint64
	known   int64
	// resultsFrom is the saved view the results were read from, or nil for
	// the newest results, and choice the operator's choice of results (see
	// results.go).
	resultsFrom *store.View
	choice      resultsChoice
	// paletteEnterHeld is set by the Enter that selects a palette action and cleared by the next other key.
	// While it is set, Enter never submits the composer, so a held or repeated selection Enter cannot send a draft.
	paletteEnterHeld bool
}

func newComposer() textarea.Model {
	input := textarea.New()
	input.Placeholder = "Write a message"
	input.Prompt = ""
	input.ShowLineNumbers = false
	input.EndOfBufferCharacter = ' '
	input.CharLimit = 64 * 1024
	input.SetWidth(76)
	input.SetHeight(3)
	input.Focus()
	return input
}

func (m *model) ensureComposer() {
	if m.input.LineCount() == 0 {
		m.input = newComposer()
	}
	if m.surface == "" {
		m.surface = "Thread"
	}
	if m.replyTarget.kind == "" {
		m.replyTarget = threadReplyTarget()
	}
	if m.taskGroup == "" {
		m.taskGroup = store.GroupWaiting
	}
}

func composerHeight(height int) int {
	switch {
	case height >= 30:
		return 5
	case height >= 18:
		return 3
	case height >= 10:
		return 2
	default:
		return 1
	}
}

func (m *model) sizeComposer() {
	width := m.width
	if width == 0 {
		width = 80
	}
	height := m.height
	if height == 0 {
		height = 24
	}
	m.input.SetWidth(max(10, width-2))
	m.input.SetHeight(composerHeight(height))
}

// ErrReload is what RunDevelopment returns when the operator pressed F5,
// so the development launcher rebuilds the application and opens it again.
var ErrReload = errors.New("reload development TUI")

func Run(socket, space string) error {
	return run(socket, space, false)
}

// RunDevelopment runs the TUI as Run does, and F5 reloads it (reload).
func RunDevelopment(socket, space string) error {
	return run(socket, space, true)
}

func run(socket, space string, development bool) error {
	m, err := newClient(socket, space, development)
	if err != nil {
		return err
	}
	final, err := tea.NewProgram(m).Run()
	if err == nil && final.(model).reloading {
		return ErrReload
	}
	return err
}

// newClient is the client a launch opens: nothing read yet, the Thread
// surface, and the send the outbox kept, if any.
func newClient(socket, space string, development bool) (model, error) {
	outbox := filepath.Join(filepath.Dir(socket), "outbox")
	pending, err := loadPending(outbox, space)
	if err != nil {
		return model{}, err
	}
	m := model{development: development, socket: socket, space: space, outbox: outbox, input: newComposer(), width: 80, height: 24, pending: pending, surface: "Thread", replyTarget: threadReplyTarget(), taskGroup: store.GroupWaiting}
	if pending != nil {
		m.notice = lostSendNotice
	}
	m.sizeComposer()
	return m, nil
}

// reload ends a development client for the launcher to rebuild and open
// again, which also stops and restarts its private host. It ends the
// client as Esc does, so nothing the client holds in memory reaches the
// next one: the connection read in flight is abandoned with the host that
// would answer it, the inspection and grant-list targets the operator set
// (reads.go rule 3) and a saved view chosen as the results (results.go)
// are forgotten, and the dropped-reads row ends. The next client opens as
// any launch does: its first snapshot takes the read slot (initialSnapshot),
// and the send the outbox kept comes back with its notice (newClient).
//
// What the operator is still waiting for refuses the reload instead, each
// already on screen: a draft in the composer, and in the status line a
// request the operator sent that the host has not answered (busy) and a
// typed read that is pending (reads.go rule 8). The refusal changes only the notice,
// a message the client shows on its own, so it records no write (rule 9)
// and leaves the reads as they were.
func (m model) reload() (model, tea.Cmd) {
	switch {
	case m.input.Value() != "":
		m.notice = "Send or clear your draft before reloading"
	case m.busy:
		m.notice = "Wait for the host request in flight before reloading"
	case m.reads.typedPending():
		m.notice = "Wait for the pending read before reloading"
	default:
		m.reloading = true
		return m, tea.Quit
	}
	return m, nil
}

func requestTimeout(command string) time.Duration {
	switch command {
	case "launch-worker", "send-worker", "observe-worker", "read-worker", "reconcile-worker", "attach-worker", "interrupt-worker", "select-worker", "admit-worker", "invoke-view-action":
		return protocol.LongRequestTimeout
	default:
		return 5 * time.Second
	}
}

func mutationCommand(command string) bool {
	switch command {
	case "send", "save-project", "save-skill-source", "edit-skill", "cancel-attempt", "continue-attempt", "edit-memory", "propose-memory", "reject-memory", "accept-memory", "add-result", "save-view", "save-custom-view", "invoke-view-action",
		"create-task", "queue-task", "start-task", "park-task", "resume-task", "close-task", "add-dependency", "add-hold", "release-hold", "open-decision", "settle-decision", "link-factory", "record-turn", "launch-worker", "reconcile-worker", "observe-worker", "send-worker", "interrupt-worker", "cancel-task", "select-worker", "admit-worker",
		"register-connection", "pause-connection", "resume-connection", "replace-connection-account", "reconnect-connection", "remove-connection", "grant-connection", "revoke-connection-grant", "start-connection-auth", "complete-connection-auth", "confirm-connection-identity", "refresh-connection-auth", "invoke-action", "reconcile-action", "issue-capability", "settle-provider-question", "reconcile-provider-question",
		"routine-create", "routine-revise", "routine-enable", "routine-run", "routine-run-cancel", "routine-pause", "routine-resume", "routine-pause-all", "routine-delete":
		return true
	default:
		return false
	}
}

func (m model) request(req protocol.Request, send bool) tea.Cmd {
	_, read := connectionRead(req.Command)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), requestTimeout(req.Command))
		defer cancel()
		r, err := protocol.Call(ctx, m.socket, req)
		return response{value: r, err: err, send: send, command: req.Command, connectionID: req.ConnectionID, attemptID: req.OAuthAttemptID, mutation: mutationCommand(req.Command), decision: req.Command == "accept-memory" || req.Command == "reject-memory", interactive: send || mutationCommand(req.Command) || clearsBusy(req.Command) || req.Command == "accept-memory" || req.Command == "reject-memory" || req.Command == "open-view" || req.Command == "list-skills" || req.Command == "read-skill" || req.Command == "list-projects", history: m.history, known: m.known, losses: m.reads.losses, operator: !read, resultsRead: m.choice.sent, name: req.Name}
	}
}
func nextPoll() tea.Cmd { return tea.Tick(time.Second, func(time.Time) tea.Msg { return pollTick{} }) }
func (m model) poll() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r, err := protocol.Call(ctx, m.socket, protocol.Request{Command: "updates", Space: m.space, After: m.sequence})
		return pollResponse{updates: r.Updates, err: err}
	}
}
func (m model) Init() tea.Cmd {
	m.ensureComposer()
	return tea.Batch(textarea.Blink, func() tea.Msg { return initialSnapshot{} }, nextPoll())
}

func surfaceForCommand(command string) string {
	switch command {
	case "continue-attempt":
		return "Thread"
	case "board", "inspect-task", "read-worker":
		return "Tasks"
	case "routine-list", "routine-inspect", "routine-history", "routine-preview", "routine-run-inspect":
		return "Routines"
	case "list-connections", "inspect-connection", "list-connection-grants", "list-provider-questions", "inspect-provider-question":
		return "Connections"
	case "list-results", "inspect-result", "export-result", "open-view":
		return "Results"
	case "list-memory-sources", "inspect-memory", "inspect-served-sources":
		return "Memory"
	case "list-skills", "list-skill-sources", "read-skill":
		return "Skills"
	case "list-views", "inspect-view", "evaluate-view", "query-view":
		return "Views"
	default:
		return ""
	}
}

func newRequestID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func rejectionOf(err error) *protocol.Rejection {
	var rejection *protocol.Rejection
	if errors.As(err, &rejection) {
		return rejection
	}
	return nil
}

// applySnapshot installs snapshot, sent in store history history, apart
// from the decision page and each list, board or item k keeps (see kept).
// The caller reconciles the selections once, against the projection this
// leaves.
func (m model) applySnapshot(snapshot store.Snapshot, engineConfigured bool, history uint64, k pieces) model {
	if !k.has(pieceDecisionPage) && (len(m.decisions) == 0 || len(snapshot.Decisions) == 0 || m.decisions[0].ID != snapshot.Decisions[0].ID || m.decisions[0].Revision != snapshot.Decisions[0].Revision) {
		m.decisionPage = 0
	}
	m.threadID = snapshot.ThreadID
	m.threadRevision = snapshot.ThreadRevision
	m.engineConfigured = engineConfigured
	m.messages = snapshot.Messages
	m.attempts = snapshot.Attempts
	m.decisions = snapshot.Decisions
	m = m.applyConnections(snapshot.Connections)
	if !k.has(pieceMemory) {
		m.memory = snapshot.Memory
	}
	if !k.has(pieceQuestions) {
		m.questions = projectAuthoritativeQuestions(m.questions, snapshot.ProviderQuestions)
	}
	if !k.has(pieceRoutines) {
		m.routines = append([]store.RoutineView{}, snapshot.Routines...)
	}
	if snapshot.Board != nil && !k.has(pieceBoard) {
		board := *snapshot.Board
		m.board = &board
	}
	// A chosen view leaves the results, whatever saved views the snapshot
	// installs, and is read once more (readView): its results are kept as
	// the newest, no longer the rows shown, unless a Results list written
	// after its send is kept instead. Otherwise they show (see results.go).
	switch {
	case m.choice.name != "":
		m.choice.wanted = true
		m.choice.latest = m.choice.latest && snapshot.Results == nil
		if snapshot.Results != nil && !k.has(pieceResults) {
			m.choice.newest, m.choice.newestTruncated = snapshot.Results, snapshot.ResultsTruncated
		}
	case snapshot.Results != nil && !k.has(pieceResults):
		m = m.showResults(snapshot.Results, snapshot.ResultsTruncated, nil)
	}
	if snapshot.Projects != nil && !k.has(pieceProjects) {
		m.projects = append([]store.Project{}, snapshot.Projects...)
	}
	if snapshot.SkillSources != nil && !k.has(pieceSkills) {
		m.skills = append([]store.SkillSource{}, snapshot.SkillSources...)
	}
	if snapshot.Views != nil && !k.has(pieceViews) {
		m.views = append([]store.View{}, snapshot.Views...)
	}
	// A snapshot sent before the latest resynchronization numbers its
	// sequence in a store history since left, so it applies its projection
	// but says nothing about the update position.
	if history == m.history {
		m.sequence = snapshot.Sequence
		m.known = max(m.known, snapshot.Sequence)
	}
	return m
}

// applyConnections replaces the shown connections with a connection list or
// snapshot. The custody states earlier inspections read describe rows this
// replaces, so they are dropped with them; the inspection and grant-list
// targets are then read again (see readDone).
func (m model) applyConnections(connections []store.Connection) model {
	m.connections = append([]store.Connection{}, connections...)
	m.credentialStates = nil
	return m
}

// applyInspection replaces one shown connection's row, and the custody state
// shown with it, with an inspection's. An inspection of a connection that is
// not shown, or of another account epoch than the one shown, is not applied:
// it describes a credential the shown row is not about.
func (m model) applyInspection(connection store.Connection, credentialState string) model {
	id := connection.ConnectionID
	index := m.shownRow(connection)
	if index < 0 {
		return m
	}
	m.connections = slices.Clone(m.connections)
	m.connections[index] = connection
	states := make(map[string]string, len(m.credentialStates)+1)
	for shownID, state := range m.credentialStates {
		states[shownID] = state
	}
	delete(states, id)
	if credentialState != "" {
		states[id] = credentialState
	}
	m.credentialStates = states
	return m
}

// shownRow is the index of the shown row of connection's connection at its
// account epoch, or -1 if no such row is shown.
func (m model) shownRow(connection store.Connection) int {
	return slices.IndexFunc(m.connections, func(shown store.Connection) bool {
		return shown.ConnectionID == connection.ConnectionID && shown.AccountEpoch == connection.AccountEpoch
	})
}

// dropCustody forgets the custody state shown for connection id, so the
// Connections detail shows it as unknown instead of as current.
func (m model) dropCustody(id string) model {
	if _, ok := m.credentialStates[id]; ok {
		m.credentialStates = maps.Clone(m.credentialStates)
		delete(m.credentialStates, id)
	}
	return m
}

// handleResponse applies a response. A connection-state read's answer
// frees the slot for the next wanted read only if its token matches the
// read in flight (finishRead); any other is not applied and leaves the slot
// as it is. This is the one place a read's answer is applied: a background
// read's only to connection state (see applyBackground), and not at all
// when it was discarded; any other as every answer is, apart from
// connection state when it was discarded (see applyDiscarded); an answer
// then keeps what was written while it waited for the slot, and a snapshot
// that applies leaves each list, board or item an answer wrote while it
// was in flight, which it then owes a confirmation for (see kept and
// owesSnapshot); a snapshot that does not apply owes none, nor does one
// when the answers delivered while it was in flight wrote nothing it
// carries, such as a Results list ignored while a view is chosen.
// Connection-state reads never set the busy state, so their answers never
// clear it; a typed /view-open, which is not one, sets it.
func (m model) handleResponse(msg response) (model, tea.Cmd) {
	if msg.own {
		return m.viewAnswer(msg)
	}
	kind, read := connectionRead(msg.command)
	if !read {
		if msg.interactive && (!m.busy || m.busyCommand == "" || m.busyCommand == msg.command) {
			m.busy = false
			m.busyCommand = ""
		}
		m, cmd := m.applyResponse(msg)
		// The client's own read of a view waits for every read of a view
		// to be answered (results.go rule 3).
		m, view := m.readView()
		return m, tea.Batch(cmd, view)
	}
	sent, connectionID, token, sentAt, discard := m.reads.inFlightOrigin, m.reads.inFlightConnection, m.reads.token, m.reads.sentAt, m.reads.discard
	asked, sentCount := m.reads.inFlightAsked, m.reads.inFlightSent
	m, answers := m.finishRead(msg)
	if !answers {
		return m.sendRead()
	}
	// A store's sequence never goes back, so a snapshot below a sequence
	// of its history the client knew when it was sent was read from a
	// store that replaced it, as if a poll had said so: the answer starts
	// the new history.
	if snapshot := msg.value.Snapshot; snapshot != nil && msg.history == m.history && snapshot.Sequence < msg.known {
		m = m.newHistory()
		msg.history = m.history
	}
	replaced := m.replaces(kind, msg)
	var cmd tea.Cmd
	before := m
	rejected := rejectionOf(msg.err) != nil
	lost := msg.err != nil && !rejected
	if sent != readBackground {
		msg.keep = m.kept(asked, sentCount)
	}
	switch {
	case sent == readBackground:
		if !discard {
			m = m.applyBackground(msg)
		}
	case discard:
		m, cmd = m.applyDiscarded(msg)
		m = m.keepWritten(before, msg.keep, lost, rejected)
	default:
		m, cmd = m.applyResponse(msg)
		m = m.keepWritten(before, msg.keep, lost, rejected)
	}
	if !discard {
		m = m.readDone(kind, connectionID, token, sentAt, msg.err != nil, replaced)
	}
	if kind == readSnapshot && replaced {
		m.reads.confirm = m.written.owesSnapshot(sentCount)
	}
	m, next := m.sendRead()
	m, view := m.readView()
	return m, tea.Batch(cmd, next, view)
}

// newHistory starts a new store history at sequence 0: the store was
// replaced, so no sequence read before compares with one read after.
func (m model) newHistory() model {
	m.history++
	m.sequence, m.known = 0, 0
	return m
}

// lostHost records that the host could not be reached (see
// invalidateReads and dropAsked).
func (m model) lostHost() model {
	m.connected = false
	m.disconnectSeen = true
	m.reads.losses++
	return m.invalidateReads().dropAsked()
}

// answered records what msg, an answer, says about the host, whatever it
// answers: one that could not reach the host loses it, and any other, a
// rejection included, shows it connected. The notice shows the answer's
// error, or is cleared. The typed reads losses dropped unsent stay named
// until the host answers, with success or a rejection, a request the
// operator sent after the latest loss that dropped one unsent (rule 8); a
// loss that only discarded one in flight does not count, and a request
// that could not reach the host was answered by nothing.
func (m model) answered(msg response) model {
	err := msg.err
	reached := err == nil || rejectionOf(err) != nil
	m.notice = ""
	if err != nil {
		m.notice = err.Error()
	}
	m.written.wrote(pieceNotice)
	if msg.operator && reached && msg.losses >= m.reads.droppedAt {
		m.reads.dropped = nil
	}
	if !reached {
		m = m.lostHost()
	} else {
		m.connected, m.everConnected, m.disconnectSeen = true, true, false
	}
	return m
}

func (m model) applyResponse(msg response) (model, tea.Cmd) {
	m = m.answered(msg)
	if resultsRequest(msg.command) {
		m = m.resultsAnswer(msg)
		if msg.err != nil {
			// Every failure returns before reconcileSelections.
			m = m.reconcileResult()
		}
	}
	if msg.err != nil {
		rejection := rejectionOf(msg.err)
		if rejection == nil {
			if msg.mutation || msg.send {
				m.detachedMutation = safeText(msg.command) + " was not acknowledged by the host"
				m.notice = msg.err.Error()
			}
			return m, nil
		}
		if msg.command == "confirm-connection-identity" && identitySettledElsewhere(msg.err) {
			// The host no longer holds this identity, so it is off screen.
			m.pendingIdentities = dropPendingIdentities(m.pendingIdentities, func(pending pendingIdentity) bool {
				return pending.connectionID == msg.connectionID && pending.attemptID == msg.attemptID
			})
		}
		if msg.send && m.pending != nil {
			if err := clearPending(m.outbox, m.pending.RequestID); err != nil {
				m.notice = err.Error()
				return m, nil
			}
			pending, err := loadPending(m.outbox, m.space)
			if err != nil {
				m.notice = err.Error()
				return m, nil
			}
			m.pending = pending
		}
		if rejection != nil && rejection.Kind == "stale_task_revision" {
			m.notice = msg.err.Error() + "; task projection is being refreshed"
			return m.snapshot()
		}
		return m, nil
	}
	if msg.send {
		if m.pending != nil {
			if err := clearPending(m.outbox, m.pending.RequestID); err != nil {
				m.notice = err.Error()
				return m, nil
			}
		}
		pending, err := loadPending(m.outbox, m.space)
		if err != nil {
			m.notice = err.Error()
			return m, nil
		}
		m.pending = pending
		if pending != nil {
			m.notice = lostSendNotice
			return m.snapshot()
		}
	}
	if msg.command == "list-projects" {
		m.projects = msg.value.Projects
		m.written.wrote(pieceProjects)
	}
	if msg.command == "list-skills" {
		m.skills = msg.value.SkillSources
		m.written.wrote(pieceSkills)
	}
	if msg.command == "list-skill-sources" || msg.command == "edit-skill" {
		m.skills = msg.value.SkillSources
		m.written.wrote(pieceSkills)
	}
	if msg.command == "list-memory-sources" {
		m.memory = msg.value.Memories
		m.written.wrote(pieceMemory)
	}
	if msg.command == "inspect-memory" || msg.command == "edit-memory" {
		m.memoryItem = msg.value.Memory
	}
	if msg.value.ResultInspection != nil || msg.value.ResultExport != nil {
		m.resultInspection = msg.value.ResultInspection
		m.resultExport = msg.value.ResultExport
	}
	if msg.command == "list-views" {
		m.views = msg.value.Views
		m.written.wrote(pieceViews)
	}
	if msg.command == "inspect-view" {
		m.view = msg.value.View
	}
	if msg.command == "evaluate-view" || msg.command == "query-view" {
		m.viewEvaluation = msg.value.ViewEvaluation
		if msg.value.ViewEvaluation != nil {
			m.view = &msg.value.ViewEvaluation.View
		}
	}
	if msg.command == "inspect-served-sources" {
		m.servedSources = msg.value.ServedSources
	}
	if msg.command == "list-connections" {
		m = m.applyConnections(msg.value.Connections)
	}
	if msg.command == "inspect-connection" && msg.value.Connection != nil {
		m = m.applyInspection(*msg.value.Connection, msg.value.CredentialState)
	}
	if msg.command == "list-connection-grants" {
		m = m.applyGrants(msg.connectionID, msg.value.ConnectionGrants)
	}
	if (msg.command == "grant-connection" || msg.command == "revoke-connection-grant") && msg.value.ConnectionGrant != nil {
		m = m.grantChanged(*msg.value.ConnectionGrant)
	}
	if msg.command == "list-provider-questions" {
		m.questions = projectAuthoritativeQuestions(m.questions, msg.value.ProviderQuestions)
		m.written.wrote(pieceQuestions)
	}
	if msg.command == "reconcile-action" && msg.value.ActionIntent != nil {
		m.notice = "Action " + safeText(msg.value.ActionIntent.ActionCallID) + " reconciled as " + safeText(msg.value.ActionIntent.State)
	}
	if msg.command == "settle-provider-question" && msg.value.ProviderQuestion != nil {
		question := *msg.value.ProviderQuestion
		m.questions = upsertProviderQuestion(m.questions, question)
		m.written.wrote(pieceQuestions)
	}
	if msg.value.Skill != nil {
		m.skill = msg.value.Skill
		if msg.command == "read-skill" && m.skillEditRequested {
			m.skillEditRequested = false
			return m.openEditorWithNotice(editorTarget{kind: editorTargetSkill, name: msg.value.Skill.Source.Name, root: msg.value.Skill.Source.Root, expectedRevision: msg.value.Skill.Source.Revision, expectedVersion: msg.value.Skill.Version, original: msg.value.Skill.Content})
		}
	}
	if view := msg.value.View; view != nil {
		m.view = view
	}
	if msg.value.Board != nil {
		m.board = msg.value.Board
		m.written.wrote(pieceBoard)
	}
	if msg.value.Task != nil {
		m.task = msg.value.Task
	}
	if msg.command == "inspect-task" || msg.command == "read-worker" {
		m.screen = ""
		if msg.value.Screen != nil {
			m.screen = *msg.value.Screen
		}
	}
	if msg.command == "routine-list" {
		m.routines = append([]store.RoutineView{}, msg.value.RoutineViews...)
		m.written.wrote(pieceRoutines)
	}
	if msg.value.RoutineView != nil {
		view := *msg.value.RoutineView
		m.routine = &view
		m.routines = upsertRoutineView(m.routines, view)
		m.written.wrote(pieceRoutines)
	}
	if msg.command == "routine-preview" {
		m.routinePreview = append([]store.RoutineFirePreview{}, msg.value.RoutinePreview...)
	}
	if (msg.command == "routine-run-inspect" || msg.command == "routine-run-cancel") && msg.value.RoutineRun != nil {
		detail := *msg.value.RoutineRun
		m.routineRun = &detail
	}
	if msg.value.Snapshot != nil && msg.value.Snapshot.Sequence >= m.sequence {
		m = m.applySnapshot(*msg.value.Snapshot, msg.value.EngineConfigured, msg.history, msg.keep)
		if m.detachedMutation != "" && msg.command == "snapshot" {
			m.notice = m.detachedMutation + "; authoritative host projection resynchronized"
			m.detachedMutation = ""
		}
	}
	m = m.reconcileSelections()
	if msg.mutation && m.replyTargetMatchesCommand(msg.command) {
		m.replyTarget = threadReplyTarget()
	}
	if msg.value.Attach != "" {
		if cmd := attachCommand(msg.value.Attach, msg.value.AttachSocket); cmd != nil {
			attach := tea.ExecProcess(cmd, func(err error) tea.Msg { return attachFinishedMsg{err: err} })
			if msg.mutation || msg.send {
				m, read := m.snapshot()
				return m, tea.Batch(read, attach)
			}
			return m, attach
		}
		m.notice = "attach refused: host did not return a verified absolute HC socket"
	}
	if msg.err == nil && (msg.command == "start-connection-auth" || msg.command == "replace-connection-account" || msg.command == "reconnect-connection" || msg.command == "remove-connection") {
		// A new start, a replacement, or a removal drops whatever the host
		// held for the connection.
		m.pendingIdentities = dropPendingIdentities(m.pendingIdentities, func(pending pendingIdentity) bool { return pending.connectionID == msg.connectionID })
	}
	if msg.command == "start-connection-auth" && msg.err == nil && msg.value.AuthorizationURL != "" {
		m.pendingAuthorization.attemptID = msg.value.AuthAttemptID
		m.pendingAuthorization.url = msg.value.AuthorizationURL
		m.pendingAuthorization.expiresAt = msg.value.AuthExpiresAt
	}
	if msg.command == "complete-connection-auth" && msg.err == nil {
		m.pendingAuthorization.url = ""
		m.pendingAuthorization.attemptID = ""
		m.pendingAuthorization.expiresAt = 0
	}
	if (msg.command == "complete-connection-auth" || msg.command == "confirm-connection-identity") && msg.err == nil && msg.value.OAuthIdentityBinding != nil {
		m.notice = identityBindingNotice(*msg.value.OAuthIdentityBinding)
	}
	if binding := msg.value.OAuthIdentityBinding; msg.command == "complete-connection-auth" && msg.err == nil && binding != nil && binding.State == store.IdentityBindingPending {
		held := pendingIdentity{connectionID: msg.connectionID, attemptID: msg.attemptID, identity: binding.ConnectionIdentity}
		m.pendingIdentities = append(dropPendingIdentities(m.pendingIdentities, func(pending pendingIdentity) bool { return pending.attemptID == held.attemptID }), held)
	}
	if msg.command == "confirm-connection-identity" {
		m.pendingIdentities = dropPendingIdentities(m.pendingIdentities, func(pending pendingIdentity) bool {
			return pending.connectionID == msg.connectionID && pending.attemptID == msg.attemptID
		})
	}
	if msg.mutation || msg.decision || msg.send {
		return m.snapshot()
	}
	return m, nil
}

func (m model) replyTargetMatchesCommand(command string) bool {
	switch m.replyTarget.kind {
	case replyTask:
		return command == "send-worker"
	case replyTaskDecision:
		return command == "settle-decision"
	case replyMemoryDecision:
		return command == "accept-memory" || command == "reject-memory"
	case replyProviderQuestion:
		return command == "settle-provider-question"
	default:
		return false
	}
}

func (m model) handlePollResponse(msg pollResponse) (model, tea.Cmd) {
	if msg.err != nil {
		m.notice = "Disconnected; waiting to reconnect"
		return m.lostHost().pruneWritten(), nextPoll()
	}
	wasDisconnected := m.disconnectSeen || (m.everConnected && !m.connected)
	m.connected = true
	m.everConnected = true
	m.disconnectSeen = false
	if m.notice == "Disconnected; waiting to reconnect" {
		m.notice = ""
	}
	if msg.updates == nil {
		m.notice = "Invalid update response"
		return m, nextPoll()
	}
	// A store's sequence never goes back, and polls are answered one at a
	// time, so a poll that finds no update after a cursor below a sequence
	// the client learned in the same store history was answered by a store
	// whose latest is that cursor: one that replaced the store the client
	// learned of, as if the poll had said so. The cursor never goes back in
	// a store history, so it is at least the one this poll asked from. A
	// snapshot can leave it below what the client knew, when a poll
	// reported updates while it was in flight, but the store still has
	// them, so the next poll reports them and this does not apply unless
	// that store was replaced; the new history starts knowing nothing, so
	// one replacement is taken once.
	replaced := msg.updates.Resnapshot || len(msg.updates.Items) == 0 && m.sequence < m.known
	if wasDisconnected || replaced {
		// A read in flight may have been served by the host as it was before
		// the client lost it or it restarted, or not served at all.
		m = m.invalidateReads()
		if replaced {
			m = m.newHistory()
		}
		m.reads.owed, m.reads.owedAt = true, m.written.count
	}
	for _, item := range msg.updates.Items {
		m.known = max(m.known, item.Sequence)
	}
	var read tea.Cmd
	switch {
	case wasDisconnected || replaced || len(msg.updates.Items) > 0:
		m, read = m.snapshot()
	case (m.reads.owed || m.reads.confirm) && !m.reads.pending(readSnapshot):
		// A recovery snapshot a loss dropped unsent is still owed (see
		// dropAsked), so this poll asks for it even if another answer
		// reached the host meanwhile, with the window of its first ask.
		// Once one is sent, polls with no update do not ask for it again: a
		// recovery snapshot the host rejected is not retried on them. A
		// confirmation is asked for until a snapshot applies that owes none
		// (rule 2).
		m, read = m.owedSnapshot()
	case (m.reads.rowsFailed || m.now().Sub(m.reads.lastRows) >= idleRefreshInterval) && !m.reads.pending(readSnapshot, readList):
		// Connection-only upkeep: the list, a background read (rule 7), so
		// an idle poll changes nothing else the client shows. An idle list
		// refreshes rows read at lastRows, so it counts as wanted since
		// then and is overdue at once (rule 9); a list of failed rows is
		// wanted from this poll.
		since := m.reads.lastRows
		if m.reads.rowsFailed {
			since = m.now()
		}
		m.reads.ask(readList, readBackground, since)
		m, read = m.sendRead()
	default:
		m = m.pruneWritten()
	}
	return m, tea.Batch(read, nextPoll())
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.ensureComposer()
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.sizeComposer()
		m = m.reconcileSelections()
		return m, nil
	case tea.PasteMsg:
		if m.paletteOpen {
			m.paletteQuery += msg.Content
			m.paletteIndex = 0
			return m, nil
		}
		m.input.InsertString(msg.Content)
		return m, nil
	case editorFinishedMsg:
		return m.handleEditorFinished(msg)
	case attachFinishedMsg:
		if msg.err != nil {
			m.notice = "Worker attach ended with an error: " + msg.err.Error()
		} else {
			m.notice = "Worker attach session ended"
		}
		return m, nil
	case pollTick:
		return m, m.poll()
	case pollResponse:
		return m.handlePollResponse(msg)
	case response:
		return m.handleResponse(msg)
	case initialSnapshot:
		return m.snapshot()
	case tea.KeyPressMsg:
		return m.handleKeyPress(msg)
	default:
		if !m.bodyFocus && !m.paletteOpen {
			if !m.input.Focused() {
				m.input.Focus()
			}
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		}
		return m, nil
	}
}

func (m model) handleKeyPress(msg tea.KeyPressMsg) (model, tea.Cmd) {
	key := msg.String()
	// Ctrl+C always detaches the client, including while the palette is open.
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	if m.paletteOpen {
		return m.handlePaletteKey(msg)
	}
	// The Enter that selected a palette action, and every repeat of it, must not submit whatever the composer holds,
	// whichever action ran and whether it succeeded or refused. Any other key ends that; Ctrl+S is such a key.
	if m.paletteEnterHeld {
		if key == "enter" {
			if !m.bodyFocus {
				return m, nil
			}
		} else {
			m.paletteEnterHeld = false
		}
	}
	if key == "f5" && m.development {
		return m.reload()
	}
	if key == "esc" {
		return m, tea.Quit
	}
	if key == "ctrl+p" || (msg.Text == ":" && m.bodyFocus) {
		m.paletteOpen = true
		m.paletteQuery = ""
		m.paletteIndex = 0
		return m, nil
	}
	if key == "ctrl+o" {
		return m.cycleSurface(1)
	}
	if key == "tab" || key == "shift+tab" {
		m.bodyFocus = !m.bodyFocus
		if m.bodyFocus {
			m.input.Blur()
		} else {
			m.input.Focus()
		}
		return m, nil
	}
	if len(m.decisions) > 0 && len(m.decisionPages()) > 1 && (key == "down" || key == "up") {
		if key == "down" && m.decisionPage+1 < len(m.decisionPages()) {
			m.decisionPage++
			m.written.wrote(pieceDecisionPage)
		}
		if key == "up" && m.decisionPage > 0 {
			m.decisionPage--
			m.written.wrote(pieceDecisionPage)
		}
		return m, nil
	}
	if key == "pgup" {
		m.scroll += max(1, m.bodyHeight()-1)
		return m, nil
	}
	if key == "pgdown" {
		m.scroll = max(0, m.scroll-max(1, m.bodyHeight()-1))
		return m, nil
	}
	switch key {
	case "ctrl+r":
		if m.busy {
			return m, nil
		}
		if m.pending != nil {
			if err := syncDir(m.outbox); err != nil {
				m.notice = err.Error()
				return m, nil
			}
			m.busy = true
			m.busyCommand = m.pending.Command
			return m, m.request(*m.pending, true)
		}
		return m.refresh()
	case "ctrl+x":
		return m.cancelActiveAttempt()
	case "ctrl+e":
		return m.openComposerEditor()
	case "ctrl+y", "ctrl+n":
		return m.answerSelectedMemoryDecision(key == "ctrl+y")
	case "ctrl+s":
		return m.submitComposer()
	}
	if m.bodyFocus {
		if handled, next, cmd := m.handleSurfaceKey(msg); handled {
			return next, cmd
		}
		return m, nil
	}
	switch key {
	case "enter":
		return m.submitComposer()
	case "ctrl+j", "alt+enter":
		m.input.InsertString("\n")
		return m, nil
	}
	if !m.input.Focused() {
		m.input.Focus()
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m model) cancelActiveAttempt() (model, tea.Cmd) {
	if m.busy || m.pending != nil || len(m.decisions) > 0 || m.continuableAttempt() != 0 {
		return m, nil
	}
	id := m.cancelableAttempt()
	if id == 0 {
		return m, nil
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	req := protocol.Request{Command: "cancel-attempt", Space: m.space, RequestID: requestID, AttemptID: id}
	return m.submitRequest(req, false)
}

// continuationUsage is the refusal for a malformed /attempt-continue.
const continuationUsage = "Usage: /attempt-continue ATTEMPT_ID (continuing may repeat external effects)"

// continuationRequest parses /attempt-continue ID. Continuing starts a new attempt that may repeat external effects,
// so it runs only when a submitted composer command names the attempt that is awaiting continuation at submit time.
func (m model) continuationRequest(parts []string, requestID string) (protocol.Request, bool, string) {
	if len(parts) != 2 {
		return protocol.Request{}, false, continuationUsage
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return protocol.Request{}, false, continuationUsage
	}
	if refusal := m.continuationRefusal(id); refusal != "" {
		return protocol.Request{}, false, refusal
	}
	return protocol.Request{Command: "continue-attempt", Space: m.space, RequestID: requestID, AttemptID: id}, true, ""
}

// continuationRefusal explains why attempt id cannot be continued now, or returns "" when it can.
// Each refusal fits the 80-column notice row so the attempt numbers stay visible.
// submitComposer has already refused while a host request is unacknowledged.
func (m model) continuationRefusal(id int64) string {
	current := m.continuableAttempt()
	switch {
	case current == 0:
		return fmt.Sprintf("No uncertain attempt is awaiting continuation; attempt #%d was not continued", id)
	case id != current:
		return fmt.Sprintf("Attempt #%d is not awaiting continuation; attempt #%d is", id, current)
	case len(m.decisions) > 0:
		return "Answer the waiting Memory decision before continuing an attempt"
	case m.compactContinuation():
		return "Resize the terminal to continue explicitly"
	}
	return ""
}

func (m model) compactContinuation() bool {
	return m.width < 70 || m.height < 6 || lipgloss.Width("Sum · "+safeText(m.space)) > m.width
}

const continuationWarning = "Continuing may repeat external effects."

// continuationHint names the exact command that continues attempt id.
func continuationHint(id int64) string {
	return fmt.Sprintf("Send /attempt-continue %d to continue it; uncertainty is not canceled away", id)
}

func (m model) submitRequest(req protocol.Request, clearComposer bool) (model, tea.Cmd) {
	if validPendingCommand(req.Command) {
		if err := savePending(m.outbox, req); err != nil {
			m.notice = err.Error()
			if _, statErr := os.Stat(filepath.Join(m.outbox, req.RequestID+".json")); statErr == nil {
				m.pending = &req
				if clearComposer {
					m.input.SetValue("")
				}
				m.notice += " — a pending record exists"
			}
			return m, nil
		}
		m.pending = &req
		if clearComposer {
			m.input.SetValue("")
		}
		m.busy = true
		m.busyCommand = req.Command
		return m, m.request(req, true)
	}
	if clearComposer {
		m.input.SetValue("")
	}
	if kind, read := connectionRead(req.Command); read {
		// A connection-state read has nothing to acknowledge and never holds
		// the busy state, so mutations do not wait for it: it is wanted
		// until the slot sends it, and the header shows it pending.
		return m.want(kind, req.ConnectionID, readTyped)
	}
	m.busy = true
	m.busyCommand = req.Command
	if resultsRequest(req.Command) {
		return m.chooseResults(req.Name).readResults(req)
	}
	return m, m.request(req, false)
}

func (m model) submitComposer() (model, tea.Cmd) {
	m.ensureComposer()
	if m.busy || m.pending != nil {
		m.notice = "A host request is still unacknowledged; Ctrl+R retries it"
		return m, nil
	}
	text := m.input.Value()
	if strings.TrimSpace(text) == "" {
		return m, nil
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "/help" {
		m.help = !m.help
		if m.help {
			// Help renders in Thread, so showing it from another surface switches there.
			m.surface = "Thread"
		}
		m.scroll = 0
		m.input.SetValue("")
		return m, nil
	}
	if trimmed == "/edit" {
		return m.openComposerEditor()
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	if strings.HasPrefix(trimmed, "/") {
		req, ok, usage := m.parseSlashCommand(text, requestID)
		if !ok {
			m.notice = usage
			return m, nil
		}
		if surface := surfaceForCommand(req.Command); surface != "" {
			m.surface = surface
			m.scroll = 0
		}
		return m.submitRequest(req, true)
	}
	if m.replyTarget.kind != replyThread {
		req, ok, usage := m.requestForReplyTarget(text, requestID)
		if !ok {
			m.notice = usage
			return m, nil
		}
		return m.submitRequest(req, true)
	}
	req := protocol.Request{Command: "send", Space: m.space, RequestID: requestID, Text: text}
	return m.submitRequest(req, true)
}

func (m model) displayedTaskRevision(id int64) (int64, bool) {
	if task := findTask(m.board, id); task != nil && task.Revision > 0 {
		return task.Revision, true
	}
	if m.task != nil && m.task.ID == id && m.task.Revision > 0 {
		return m.task.Revision, true
	}
	return 0, false
}

func (m model) parseSlashCommand(text, requestID string) (protocol.Request, bool, string) {
	trimmed := strings.TrimSpace(text)
	parts := strings.Fields(trimmed)
	if len(parts) > 0 && (parts[0] == "/board" || parts[0] == "/result-add" || strings.HasPrefix(parts[0], "/task-")) {
		req, ok := taskRequest(m.space, trimmed, requestID)
		if ok && revisionGuardedTaskCommand(req.Command) {
			revision, displayed := m.displayedTaskRevision(req.TaskID)
			if !displayed {
				return req, false, "Open /board or /task-inspect for the current task projection before lifecycle mutations"
			}
			req.ExpectedRevision = revision
		}
		return req, ok, taskUsage()
	}
	if len(parts) > 0 && (parts[0] == "/connections" || parts[0] == "/questions" || strings.HasPrefix(parts[0], "/connection-") || strings.HasPrefix(parts[0], "/question-")) {
		req, ok := connectionRequest(trimmed, requestID, m.connections)
		req.Space = m.space
		return req, ok, connectionUsage()
	}
	if len(parts) > 0 && strings.HasPrefix(parts[0], "/attempt-") {
		if parts[0] != "/attempt-continue" {
			return protocol.Request{}, false, continuationUsage
		}
		return m.continuationRequest(parts, requestID)
	}
	if len(parts) > 0 && (parts[0] == "/routines" || strings.HasPrefix(parts[0], "/routine-")) {
		req, ok := routineRequest(m.space, trimmed, requestID)
		return req, ok, routineUsage()
	}
	if strings.HasPrefix(trimmed, "/memory") || strings.HasPrefix(trimmed, "/result-") || trimmed == "/results" || strings.HasPrefix(trimmed, "/views") || strings.HasPrefix(trimmed, "/view-inspect") || strings.HasPrefix(trimmed, "/view-evaluate") || strings.HasPrefix(trimmed, "/view-query") || strings.HasPrefix(trimmed, "/served-") {
		req, ok := domainReadRequest(m.space, trimmed)
		if ok {
			return req, true, ""
		}
		if !strings.HasPrefix(trimmed, "/memory-edit") && !strings.HasPrefix(trimmed, "/memory-propose") && !strings.HasPrefix(trimmed, "/view-custom-save") && !strings.HasPrefix(trimmed, "/view-action") {
			return protocol.Request{}, false, domainUsage()
		}
	}
	if trimmed == "/projects" {
		return protocol.Request{Command: "list-projects", Space: m.space}, true, ""
	}
	if len(parts) > 0 && parts[0] == "/skills" {
		if len(parts) > 2 {
			return protocol.Request{}, false, "Usage: /skills [PROJECT_ROOT]"
		}
		req := protocol.Request{Command: "list-skill-sources", Space: m.space}
		if len(parts) == 2 {
			req.ProjectRoot = parts[1]
		}
		return req, true, ""
	}
	if len(parts) > 0 && parts[0] == "/skill-read" {
		if len(parts) != 2 {
			return protocol.Request{}, false, "Usage: /skill-read NAME"
		}
		return protocol.Request{Command: "read-skill", Space: m.space, Name: parts[1]}, true, ""
	}
	if len(parts) > 0 && parts[0] == "/view-open" {
		if len(parts) != 2 {
			return protocol.Request{}, false, "Usage: /view-open NAME"
		}
		return protocol.Request{Command: "open-view", Space: m.space, Name: parts[1]}, true, ""
	}
	req := protocol.Request{Command: "send", Space: m.space, RequestID: requestID, Text: text}
	if strings.HasPrefix(trimmed, "/project-add ") {
		var config struct {
			Name     string `json:"name"`
			Root     string `json:"root"`
			Revision int64  `json:"revision"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(trimmed, "/project-add ")), &config); err != nil {
			return protocol.Request{}, false, "Usage: /project-add JSON with name, root, revision"
		}
		req = protocol.Request{Command: "save-project", Space: m.space, RequestID: requestID, Name: config.Name, Root: config.Root, TargetRevision: config.Revision}
	}
	if strings.HasPrefix(trimmed, "/memory-propose ") {
		var config struct {
			Name     string `json:"name"`
			Content  string `json:"content"`
			Revision int64  `json:"revision"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(trimmed, "/memory-propose ")), &config); err != nil {
			return protocol.Request{}, false, "Usage: /memory-propose JSON with name, content, revision"
		}
		req = protocol.Request{Command: "propose-memory", Space: m.space, RequestID: requestID, Name: config.Name, Text: config.Content, TargetRevision: config.Revision}
	}
	if strings.HasPrefix(trimmed, "/skill-add ") {
		var config struct {
			Name     string `json:"name"`
			Root     string `json:"root"`
			Path     string `json:"path"`
			Scope    string `json:"scope"`
			Revision int64  `json:"revision"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(trimmed, "/skill-add ")), &config); err != nil {
			return protocol.Request{}, false, "Usage: /skill-add {\"name\":\"review\",\"root\":\"/project\",\"path\":\"SKILL.md\"}"
		}
		req = protocol.Request{Command: "save-skill-source", Space: m.space, RequestID: requestID, Name: config.Name, Root: config.Root, RelativePath: config.Path, Scope: config.Scope, TargetRevision: config.Revision}
	}
	if len(parts) > 0 && parts[0] == "/view-save" {
		if len(parts) != 3 || (parts[2] != "text" && parts[2] != "markdown" && parts[2] != "all") {
			return protocol.Request{}, false, "Usage: /view-save NAME text|markdown|all"
		}
		kind := parts[2]
		if kind == "all" {
			kind = ""
		}
		req = protocol.Request{Command: "save-view", Space: m.space, RequestID: requestID, Name: parts[1], Kind: kind}
		if m.view != nil && m.view.Name == parts[1] {
			req.TargetRevision = m.view.Revision
		}
	}
	if strings.HasPrefix(trimmed, "/memory-edit ") || strings.HasPrefix(trimmed, "/skill-edit ") || strings.HasPrefix(trimmed, "/view-custom-save ") || strings.HasPrefix(trimmed, "/view-action ") {
		parsed, ok := domainMutationRequest(m.space, trimmed, requestID)
		if !ok {
			return protocol.Request{}, false, domainUsage()
		}
		req = parsed
	}
	if req.Command == "send" {
		// Hyphenated command namespaces are reserved: a mistyped verb is refused and kept, never sent as a message.
		for _, namespace := range []string{"/view-", "/skill-", "/project-"} {
			if strings.HasPrefix(parts[0], namespace) {
				return protocol.Request{}, false, "Unknown " + namespace + " command; nothing was sent"
			}
		}
	}
	return req, true, ""
}

func (m model) requestForReplyTarget(text, requestID string) (protocol.Request, bool, string) {
	target := m.replyTarget
	switch target.kind {
	case replyTask:
		return protocol.Request{Command: "send-worker", Space: m.space, RequestID: requestID, TaskID: target.taskID, Text: text}, true, ""
	case replyTaskDecision:
		return protocol.Request{Command: "settle-decision", Space: m.space, RequestID: requestID, TaskID: target.taskID, DecisionID: target.decisionID, DecisionRevision: target.revision, Text: text}, true, ""
	case replyMemoryDecision:
		answer := strings.ToLower(strings.TrimSpace(text))
		command := ""
		switch answer {
		case "y", "yes", "accept":
			command = "accept-memory"
		case "n", "no", "reject":
			command = "reject-memory"
		default:
			return protocol.Request{}, false, "Decision reply must be accept/yes/y or reject/no/n"
		}
		return protocol.Request{Command: command, Space: m.space, DecisionID: target.decisionID, DecisionRevision: target.revision, TargetRevision: target.targetRevision}, true, ""
	case replyProviderQuestion:
		fields := strings.Fields(text)
		operation := "allow"
		choice := strings.TrimSpace(text)
		if target.requireOperation && (len(fields) == 0 || (fields[0] != "allow" && fields[0] != "decline")) {
			return protocol.Request{}, false, "Provider question reply from a view must start with allow or decline"
		}
		if len(fields) > 0 && (fields[0] == "allow" || fields[0] == "decline") {
			operation = fields[0]
			choice = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), fields[0]))
		}
		if choice == "" {
			if len(fields) > 0 && (fields[0] == "allow" || fields[0] == "decline") {
				choice = fields[0]
			} else {
				choice = target.choice
			}
		}
		if choice == "" {
			return protocol.Request{}, false, "Provider question reply requires one of its exact choices"
		}
		return protocol.Request{Command: "settle-provider-question", Space: m.space, RequestID: requestID, QuestionID: target.questionID, ProviderRequestID: target.providerRequestID, ProviderRequestVersion: target.providerRequestVersion, QuestionOperation: operation, Choice: choice, SettledBy: "tui"}, true, ""
	default:
		return protocol.Request{}, false, "Unknown reply target"
	}
}

func (m model) handleEditorFinished(msg editorFinishedMsg) (model, tea.Cmd) {
	defer os.Remove(msg.path)
	if msg.err != nil {
		m.notice = "Editor did not complete; draft preserved: " + msg.err.Error()
		return m, nil
	}
	content, err := readEditorDraft(msg.path)
	if err != nil {
		m.notice = "Editor result was not loaded; draft preserved: " + err.Error()
		return m, nil
	}
	if content == msg.target.original {
		m.notice = "Editor closed without changes"
		return m, nil
	}
	if msg.target.kind != editorTargetComposer && (m.busy || m.pending != nil) {
		m.notice = "Edited content was not submitted because another host request is unacknowledged; no host state was overwritten"
		return m, nil
	}
	switch msg.target.kind {
	case editorTargetComposer:
		m.input.SetValue(content)
		m.input.Focus()
		m.bodyFocus = false
		m.notice = "Edited draft loaded"
		return m, nil
	case editorTargetMemory:
		requestID, idErr := newRequestID()
		if idErr != nil {
			m.notice = idErr.Error()
			return m, nil
		}
		req := protocol.Request{Command: "edit-memory", Space: m.space, RequestID: requestID, Name: msg.target.name, Text: content, Scope: msg.target.scope, ProjectRoot: msg.target.projectRoot, ExpectedRevision: msg.target.expectedRevision}
		return m.submitRequest(req, false)
	case editorTargetSkill:
		requestID, idErr := newRequestID()
		if idErr != nil {
			m.notice = idErr.Error()
			return m, nil
		}
		req := protocol.Request{Command: "edit-skill", Space: m.space, RequestID: requestID, Name: msg.target.name, Root: msg.target.root, Text: content, ExpectedRevision: msg.target.expectedRevision, ExpectedVersion: msg.target.expectedVersion}
		return m.submitRequest(req, false)
	default:
		m.notice = "Editor target is no longer available; draft preserved"
		return m, nil
	}
}

func (m model) cancelableAttempt() int64 {
	for i := len(m.attempts) - 1; i >= 0; i-- {
		if m.attempts[i].State == "pending" || m.attempts[i].State == "dispatching" {
			return m.attempts[i].ID
		}
	}
	return 0
}

func (m model) fitNoticeRow() string {
	text := strings.Join(strings.Fields(safeText(m.notice)), " ")
	width := m.width
	if width > 1 {
		width--
	}
	if width < 1 {
		return text
	}
	return lipgloss.NewStyle().MaxWidth(width).MaxHeight(1).Render(text)
}

func (m model) ctrlRShortcut() string {
	if m.busy {
		return ""
	}
	if m.pending != nil {
		return "Ctrl+R retries the same request"
	}
	return "Ctrl+R refresh"
}

func (m model) continuableAttempt() int64 {
	for _, a := range m.attempts {
		if a.State != "uncertain" {
			continue
		}
		continued := false
		for _, other := range m.attempts {
			if other.ParentAttemptID == a.ID && other.State != "canceled" {
				continued = true
				break
			}
		}
		if !continued {
			return a.ID
		}
	}
	return 0
}

func (m model) decisionPages() []string {
	if len(m.decisions) == 0 || m.height < 8 || m.width < 30 {
		return nil
	}
	d := m.currentMemoryDecision()
	if d == nil {
		return nil
	}
	text := fmt.Sprintf("Memory name: %s\nTarget revision: %d\nContent: %s", strconv.QuoteToASCII(d.Name), d.TargetRevision, strconv.QuoteToASCII(d.Content))
	lines := strings.Split(lipgloss.Wrap(text, m.width-1, ""), "\n")
	perPage := max(1, m.height-5)
	var pages []string
	for len(lines) > 0 {
		n := min(perPage, len(lines))
		pages = append(pages, strings.Join(lines[:n], "\n"))
		lines = lines[n:]
	}
	return pages
}
func (m model) decisionVisible() bool {
	return len(m.decisions) > 0
}

func (m model) currentMemoryDecision() *store.Decision {
	if len(m.decisions) == 0 {
		return nil
	}
	if m.selectedDecisionID != 0 {
		for index := range m.decisions {
			if m.decisions[index].ID == m.selectedDecisionID {
				return &m.decisions[index]
			}
		}
	}
	return &m.decisions[0]
}

func (m model) answerSelectedMemoryDecision(accept bool) (model, tea.Cmd) {
	if m.busy || m.pending != nil || len(m.decisions) == 0 {
		return m, nil
	}
	if pages := m.decisionPages(); len(pages) > 1 && m.decisionPage+1 < len(pages) {
		return m, nil
	}
	d := m.currentMemoryDecision()
	if d == nil {
		return m, nil
	}
	command := "accept-memory"
	if !accept {
		command = "reject-memory"
	}
	m.busy = true
	m.busyCommand = command
	return m, m.request(protocol.Request{Command: command, Space: m.space, DecisionID: d.ID, DecisionRevision: d.Revision, TargetRevision: d.TargetRevision}, false)
}

func questionExpiryText(expiresAt int64) string {
	if expiresAt == 0 {
		return "never"
	}
	return fmt.Sprintf("%s UTC (%d)", time.UnixMilli(expiresAt).UTC().Format(time.RFC3339), expiresAt)
}

func providerQuestionAnswerCommand(question store.ProviderQuestion) string {
	choice := "allow"
	if len(question.Choices) != 0 {
		choice = question.Choices[0]
	}
	if strings.ContainsAny(choice, " \t") {
		choice = `"` + choice + `"`
	}
	return fmt.Sprintf("/question-answer %s %s %d allow %s", question.QuestionID, question.ProviderRequestID, question.ProviderRequestVersion, choice)
}
