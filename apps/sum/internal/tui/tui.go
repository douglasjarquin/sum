// Package tui provides an attachable terminal view of a Thread.
package tui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const lostSendNotice = "Unacknowledged send found"

type response struct {
	value       protocol.Response
	err         error
	send        bool
	decision    bool
	interactive bool
	command     string
}
type pollTick struct{}
type pollResponse struct {
	updates *store.Updates
	err     error
}
type model struct {
	socket, space    string
	outbox           string
	input            textinput.Model
	messages         []store.Message
	attempts         []store.Attempt
	decisions        []store.Decision
	memory           []store.Memory
	view             *store.View
	results          []store.Result
	skills           []store.SkillSource
	projects         []store.Project
	connections      []store.Connection
	questions        []store.ProviderQuestion
	routines         []store.RoutineView
	routine          *store.RoutineView
	routinePreview   []store.RoutineFirePreview
	routineRun       *store.RoutineRunDetail
	board            *store.Board
	task             *store.WorkTask
	screen           string
	skill            *protocol.Skill
	memoryItem       *store.Memory
	resultInspection *protocol.ResultInspection
	resultExport     *protocol.ResultExport
	views            []store.View
	viewEvaluation   *store.ViewEvaluation
	servedSources    []store.ServedSource
	sequence         int64
	threadID         int64
	threadRevision   int64
	engineConfigured bool
	pending          *protocol.Request
	busy             bool
	notice           string
	width            int
	height           int
	decisionPage     int
	scroll           int
	help             bool
}

func Run(socket, space string) error {
	input := textinput.New()
	input.Placeholder = "Write a message"
	input.Focus()
	outbox := filepath.Join(filepath.Dir(socket), "outbox")
	pending, err := loadPending(outbox, space)
	if err != nil {
		return err
	}
	m := model{socket: socket, space: space, outbox: outbox, input: input, width: 80, pending: pending}
	if pending != nil {
		m.notice = lostSendNotice
	}
	_, err = tea.NewProgram(m).Run()
	return err
}

func requestTimeout(command string) time.Duration {
	switch command {
	case "launch-worker", "send-worker", "observe-worker", "read-worker", "reconcile-worker", "attach-worker", "interrupt-worker", "select-worker", "admit-worker", "invoke-view-action":
		return 45 * time.Second
	default:
		return 5 * time.Second
	}
}

func (m model) request(req protocol.Request, send bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), requestTimeout(req.Command))
		defer cancel()
		r, err := protocol.Call(ctx, m.socket, req)
		return response{value: r, err: err, send: send, command: req.Command, decision: req.Command == "accept-memory" || req.Command == "reject-memory", interactive: send || clearsBusy(req.Command) || req.Command == "accept-memory" || req.Command == "reject-memory" || req.Command == "open-view" || req.Command == "list-skills" || req.Command == "read-skill" || req.Command == "list-projects"}
	}
}
func (m model) snapshot() tea.Cmd {
	return m.request(protocol.Request{Command: "snapshot", Space: m.space}, false)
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
func (m model) Init() tea.Cmd { return tea.Batch(textinput.Blink, m.snapshot(), nextPoll()) }
func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.input.SetWidth(max(10, msg.Width-4))
	case pollTick:
		return m, m.poll()
	case pollResponse:
		if msg.err != nil {
			m.notice = "Disconnected; waiting to reconnect"
			return m, nextPoll()
		}
		if msg.updates == nil {
			m.notice = "Invalid update response"
			return m, nextPoll()
		}
		if m.notice == "Disconnected; waiting to reconnect" {
			m.notice = ""
		}
		if msg.updates.Resnapshot {
			m.sequence = 0
			return m, tea.Batch(m.snapshot(), nextPoll())
		}
		if len(msg.updates.Items) > 0 {
			cmds := []tea.Cmd{m.snapshot(), nextPoll()}
			for _, item := range msg.updates.Items {
				if item.Kind == "board" {
					cmds = append(cmds, m.request(protocol.Request{Command: "board", Space: m.space}, false))
					break
				}
			}
			return m, tea.Batch(cmds...)
		}
		return m, nextPoll()
	case response:
		if msg.interactive {
			m.busy = false
		}
		if msg.err != nil {
			m.notice = msg.err.Error()
			var rejection *protocol.Rejection
			if errors.As(msg.err, &rejection) {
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
				return m, nil
			}
			return m, nil
		}
		m.notice = ""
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
				return m, m.snapshot()
			}
		}
		if msg.decision {
			return m, m.snapshot()
		}
		if msg.command == "list-projects" {
			m.projects = msg.value.Projects
		}
		if msg.command == "list-skills" {
			m.skills = msg.value.SkillSources
		}
		if msg.command == "list-skill-sources" || msg.command == "edit-skill" {
			m.skills = msg.value.SkillSources
		}
		if msg.command == "list-memory-sources" {
			m.memory = msg.value.Memories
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
			m.connections = append([]store.Connection{}, msg.value.Connections...)
		}
		if msg.command == "list-provider-questions" {
			m.questions = projectAuthoritativeQuestions(m.questions, msg.value.ProviderQuestions)
		}
		if msg.command == "reconcile-action" && msg.value.ActionIntent != nil {
			m.notice = "Action " + safeText(msg.value.ActionIntent.ActionCallID) + " reconciled as " + safeText(msg.value.ActionIntent.State)
		}
		if msg.command == "settle-provider-question" && msg.value.ProviderQuestion != nil {
			m.questions = upsertProviderQuestion(m.questions, *msg.value.ProviderQuestion)
		}
		if msg.value.Skill != nil {
			m.skill = msg.value.Skill
		}
		if msg.value.View != nil {
			m.view = msg.value.View
			m.results = msg.value.Results
		}
		if msg.value.Board != nil {
			m.board = msg.value.Board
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
		}
		if msg.value.RoutineView != nil {
			view := *msg.value.RoutineView
			m.routine = &view
			m.routines = upsertRoutineView(m.routines, view)
		}
		if msg.command == "routine-preview" {
			m.routinePreview = append([]store.RoutineFirePreview{}, msg.value.RoutinePreview...)
		}
		if (msg.command == "routine-run-inspect" || msg.command == "routine-run-cancel") && msg.value.RoutineRun != nil {
			detail := *msg.value.RoutineRun
			m.routineRun = &detail
		}
		if msg.value.Attach != "" {
			if cmd := attachCommand(msg.value.Attach, msg.value.AttachSocket); cmd != nil {
				attach := tea.ExecProcess(cmd, func(err error) tea.Msg { return response{err: err, command: "attached"} })
				if msg.send {
					return m, tea.Batch(m.snapshot(), attach)
				}
				return m, attach
			}
			m.notice = "attach refused: host did not return a verified absolute HC socket"
		}
		if msg.value.Snapshot != nil && msg.value.Snapshot.Sequence >= m.sequence {
			if len(m.decisions) == 0 || len(msg.value.Snapshot.Decisions) == 0 || m.decisions[0].ID != msg.value.Snapshot.Decisions[0].ID || m.decisions[0].Revision != msg.value.Snapshot.Decisions[0].Revision {
				m.decisionPage = 0
			}
			m.sequence = msg.value.Snapshot.Sequence
			m.threadID = msg.value.Snapshot.ThreadID
			m.threadRevision = msg.value.Snapshot.ThreadRevision
			m.engineConfigured = msg.value.EngineConfigured
			m.messages = msg.value.Snapshot.Messages
			m.attempts = msg.value.Snapshot.Attempts
			m.decisions = msg.value.Snapshot.Decisions
			m.memory = msg.value.Snapshot.Memory
			m.connections = append([]store.Connection{}, msg.value.Snapshot.Connections...)
			m.questions = projectAuthoritativeQuestions(m.questions, msg.value.Snapshot.ProviderQuestions)
			m.routines = append([]store.RoutineView{}, msg.value.Snapshot.Routines...)
		}
		if msg.send {
			return m, m.snapshot()
		}
	case tea.KeyPressMsg:
		if len(m.decisions) == 0 {
			switch msg.Code {
			case tea.KeyPgUp:
				m.scroll += max(1, m.height-5)
				return m, nil
			case tea.KeyPgDown:
				m.scroll = max(0, m.scroll-max(1, m.height-5))
				return m, nil
			}
		}
		switch msg.String() {
		case "ctrl+c", "esc":
			return m, tea.Quit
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
				return m, m.request(*m.pending, true)
			}
			return m, m.snapshot()
		case "down", "pgdown":
			if len(m.decisions) > 0 {
				pages := m.decisionPages()
				if m.decisionPage+1 < len(pages) {
					m.decisionPage++
				}
				return m, nil
			}
		case "up", "pgup":
			if len(m.decisions) > 0 {
				if m.decisionPage > 0 {
					m.decisionPage--
				}
				return m, nil
			}
		case "ctrl+x":
			if m.busy || m.pending != nil || len(m.decisions) > 0 || m.continuableAttempt() != 0 {
				return m, nil
			}
			id := m.cancelableAttempt()
			if id == 0 {
				return m, nil
			}
			var requestID [16]byte
			if _, err := rand.Read(requestID[:]); err != nil {
				m.notice = err.Error()
				return m, nil
			}
			req := protocol.Request{Command: "cancel-attempt", Space: m.space, RequestID: hex.EncodeToString(requestID[:]), AttemptID: id}
			if err := savePending(m.outbox, req); err != nil {
				m.notice = err.Error()
				if _, e := os.Stat(filepath.Join(m.outbox, req.RequestID+".json")); e == nil {
					m.pending = &req
				}
				return m, nil
			}
			m.pending = &req
			m.busy = true
			return m, m.request(req, true)
		case "ctrl+e":
			if m.busy || m.pending != nil || len(m.decisions) > 0 || m.width < 70 || m.height < 6 || lipgloss.Width("Sum · "+safeText(m.space)) > m.width {
				return m, nil
			}
			id := m.continuableAttempt()
			if id == 0 {
				return m, nil
			}
			var requestID [16]byte
			if _, err := rand.Read(requestID[:]); err != nil {
				m.notice = err.Error()
				return m, nil
			}
			req := protocol.Request{Command: "continue-attempt", Space: m.space, RequestID: hex.EncodeToString(requestID[:]), AttemptID: id}
			if err := savePending(m.outbox, req); err != nil {
				m.notice = err.Error()
				if _, statErr := os.Stat(filepath.Join(m.outbox, req.RequestID+".json")); statErr == nil {
					m.pending = &req
				}
				return m, nil
			}
			m.pending = &req
			m.busy = true
			return m, m.request(req, true)
		case "ctrl+y", "ctrl+n":
			if m.busy || m.pending != nil || len(m.decisions) == 0 || !m.decisionVisible() {
				return m, nil
			}
			d := m.decisions[0]
			m.busy = true
			command := "accept-memory"
			if msg.String() == "ctrl+n" {
				command = "reject-memory"
			}
			return m, m.request(protocol.Request{Command: command, Space: m.space, DecisionID: d.ID, DecisionRevision: d.Revision, TargetRevision: d.TargetRevision}, false)
		case "enter":
			if m.busy || m.pending != nil || len(m.decisions) > 0 || m.continuableAttempt() != 0 || strings.TrimSpace(m.input.Value()) == "" {
				return m, nil
			}
			var id [16]byte
			if _, err := rand.Read(id[:]); err != nil {
				m.notice = err.Error()
				return m, nil
			}
			text := m.input.Value()
			parts := strings.Fields(text)
			if len(parts) > 0 && (parts[0] == "/board" || strings.HasPrefix(parts[0], "/task-")) {
				req, ok := taskRequest(m.space, text, hex.EncodeToString(id[:]))
				if !ok {
					m.notice = taskUsage()
					return m, nil
				}
				m.input.SetValue("")
				m.busy = true
				return m, m.request(req, false)
			}
			if len(parts) > 0 && (parts[0] == "/connections" || parts[0] == "/questions" || strings.HasPrefix(parts[0], "/connection-") || strings.HasPrefix(parts[0], "/question-")) {
				req, ok := connectionRequest(text, hex.EncodeToString(id[:]))
				req.Space = m.space
				if !ok {
					m.notice = connectionUsage()
					return m, nil
				}
				m.input.SetValue("")
				m.busy = true
				return m, m.request(req, false)
			}
			if len(parts) > 0 && (parts[0] == "/routines" || strings.HasPrefix(parts[0], "/routine-")) {
				req, ok := routineRequest(m.space, text, hex.EncodeToString(id[:]))
				if !ok {
					m.notice = routineUsage()
					return m, nil
				}
				m.input.SetValue("")
				m.busy = true
				return m, m.request(req, false)
			}
			if strings.HasPrefix(text, "/memory") || strings.HasPrefix(text, "/result-") || strings.HasPrefix(text, "/views") || strings.HasPrefix(text, "/view-inspect") || strings.HasPrefix(text, "/view-evaluate") || strings.HasPrefix(text, "/view-query") || strings.HasPrefix(text, "/served-") {
				req, ok := domainReadRequest(m.space, text)
				if !ok {
					if !strings.HasPrefix(text, "/memory-edit") && !strings.HasPrefix(text, "/memory-propose") && !strings.HasPrefix(text, "/view-custom-save") && !strings.HasPrefix(text, "/view-action") {
						m.notice = domainUsage()
						return m, nil
					}
				} else {
					m.input.SetValue("")
					m.busy = true
					return m, m.request(req, false)
				}
			}
			if text == "/help" {
				m.help = !m.help
				m.scroll = 0
				m.input.SetValue("")
				return m, nil
			}
			if text == "/projects" {
				m.input.SetValue("")
				m.busy = true
				return m, m.request(protocol.Request{Command: "list-projects", Space: m.space}, false)
			}
			if len(parts) > 0 && parts[0] == "/skills" {
				if len(parts) > 2 {
					m.notice = "Usage: /skills [PROJECT_ROOT]"
					return m, nil
				}
				m.input.SetValue("")
				m.busy = true
				req := protocol.Request{Command: "list-skill-sources", Space: m.space}
				if len(parts) == 2 {
					req.ProjectRoot = parts[1]
				}
				return m, m.request(req, false)
			}
			if len(parts) > 0 && parts[0] == "/skill-read" {
				if len(parts) != 2 {
					m.notice = "Usage: /skill-read NAME"
					return m, nil
				}
				m.input.SetValue("")
				m.busy = true
				return m, m.request(protocol.Request{Command: "read-skill", Space: m.space, Name: parts[1]}, false)
			}
			if len(parts) > 0 && parts[0] == "/view-open" {
				if len(parts) != 2 {
					m.notice = "Usage: /view-open NAME"
					return m, nil
				}
				m.input.SetValue("")
				m.busy = true
				return m, m.request(protocol.Request{Command: "open-view", Space: m.space, Name: parts[1]}, false)
			}
			req := protocol.Request{Command: "send", Space: m.space, RequestID: hex.EncodeToString(id[:]), Text: text}
			if strings.HasPrefix(text, "/project-add ") {
				var config struct {
					Name     string `json:"name"`
					Root     string `json:"root"`
					Revision int64  `json:"revision"`
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "/project-add ")), &config); err != nil {
					m.notice = "Usage: /project-add JSON with name, root, revision"
					return m, nil
				}
				req = protocol.Request{Command: "save-project", Space: m.space, RequestID: req.RequestID, Name: config.Name, Root: config.Root, TargetRevision: config.Revision}
			}
			if strings.HasPrefix(text, "/memory-propose ") {
				var config struct {
					Name     string `json:"name"`
					Content  string `json:"content"`
					Revision int64  `json:"revision"`
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "/memory-propose ")), &config); err != nil {
					m.notice = "Usage: /memory-propose JSON with name, content, revision"
					return m, nil
				}
				req = protocol.Request{Command: "propose-memory", Space: m.space, RequestID: req.RequestID, Name: config.Name, Text: config.Content, TargetRevision: config.Revision}
			}
			if strings.HasPrefix(text, "/skill-add ") {
				var config struct {
					Name     string `json:"name"`
					Root     string `json:"root"`
					Path     string `json:"path"`
					Scope    string `json:"scope"`
					Revision int64  `json:"revision"`
				}
				if err := json.Unmarshal([]byte(strings.TrimPrefix(text, "/skill-add ")), &config); err != nil {
					m.notice = "Usage: /skill-add {\"name\":\"review\",\"root\":\"/project\",\"path\":\"SKILL.md\"}"
					return m, nil
				}
				req = protocol.Request{Command: "save-skill-source", Space: m.space, RequestID: req.RequestID, Name: config.Name, Root: config.Root, RelativePath: config.Path, Scope: config.Scope, TargetRevision: config.Revision}
			}
			if len(parts) > 0 && parts[0] == "/view-save" {
				if len(parts) != 3 || (parts[2] != "text" && parts[2] != "markdown" && parts[2] != "all") {
					m.notice = "Usage: /view-save NAME text|markdown|all"
					return m, nil
				}
				kind := parts[2]
				if kind == "all" {
					kind = ""
				}
				req = protocol.Request{Command: "save-view", Space: m.space, RequestID: req.RequestID, Name: parts[1], Kind: kind}
				if m.view != nil && m.view.Name == parts[1] {
					req.TargetRevision = m.view.Revision
				}
			}
			if strings.HasPrefix(text, "/memory-edit ") || strings.HasPrefix(text, "/skill-edit ") || strings.HasPrefix(text, "/view-custom-save ") || strings.HasPrefix(text, "/view-action ") {
				parsed, ok := domainMutationRequest(m.space, text, req.RequestID)
				if !ok {
					m.notice = domainUsage()
					return m, nil
				}
				req = parsed
			}
			if err := savePending(m.outbox, req); err != nil {
				m.notice = err.Error()
				if _, statErr := os.Stat(filepath.Join(m.outbox, req.RequestID+".json")); statErr == nil {
					m.pending = &req
					m.input.SetValue("")
					m.notice += " — a pending record exists"
				}
				return m, nil
			}
			m.pending = &req
			m.input.SetValue("")
			m.busy = true
			return m, m.request(req, true)
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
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

// Ctrl+R does nothing while a request is in flight, retries a loaded pending request, and otherwise refreshes. One rendered shortcut follows those conditions so a notice cannot offer a different key.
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
	d := m.decisions[0]
	text := fmt.Sprintf("Memory name: %s\nTarget revision: %d\nContent: %s", strconv.QuoteToASCII(d.Name), d.TargetRevision, strconv.QuoteToASCII(d.Content))
	lines := strings.Split(lipgloss.Wrap(text, m.width-1, ""), "\n")
	perPage := m.height - 5
	var pages []string
	for len(lines) > 0 {
		n := min(perPage, len(lines))
		pages = append(pages, strings.Join(lines[:n], "\n"))
		lines = lines[n:]
	}
	return pages
}
func (m model) decisionVisible() bool {
	pages := m.decisionPages()
	return len(pages) > 0 && m.decisionPage >= len(pages)-1
}

func (m model) View() tea.View {
	titleText := "Sum · " + safeText(m.space)
	if len(m.decisions) > 0 {
		titleText = "Sum"
	}
	title := lipgloss.NewStyle().Bold(true).Render(titleText)
	var b strings.Builder
	fmt.Fprintln(&b, title)
	if len(m.decisions) > 0 {
		pages := m.decisionPages()
		if len(pages) == 0 {
			fmt.Fprintln(&b, "Resize the terminal to inspect this Memory decision.")
		} else {
			page := min(m.decisionPage, len(pages)-1)
			fmt.Fprintf(&b, "Memory decision · page %d/%d\n%s\n", page+1, len(pages), pages[page])
			if page == len(pages)-1 {
				fmt.Fprintln(&b, "Ctrl+Y accepts · Ctrl+N rejects")
			} else {
				fmt.Fprintln(&b, "Down: next page")
			}
		}
		if m.notice != "" {
			// The decision panel reserves one row for a notice. A wrapped socket error would push Ctrl+R below an 8-row screen.
			fmt.Fprintln(&b, m.fitNoticeRow())
		}
		if shortcut := m.ctrlRShortcut(); shortcut != "" {
			fmt.Fprintln(&b, shortcut)
		}
		return tea.NewView(b.String())
	}
	if m.help {
		fmt.Fprintln(&b, taskUsage()+" · "+connectionUsage()+" · "+routineUsage()+" · /projects · /skills · /view-open NAME · /memory · /result-inspect ID · /views · /view-evaluate NAME")
	}
	if m.board != nil {
		fmt.Fprintln(&b, "Board")
		for _, group := range []struct {
			name  string
			tasks []store.WorkTask
		}{
			{"Waiting on you", m.board.Waiting}, {"Backlog", m.board.Backlog}, {"Queued", m.board.Queued}, {"Working", m.board.Working}, {"Done", m.board.Done}, {"History", m.board.History},
		} {
			for _, task := range group.tasks {
				fmt.Fprintf(&b, "%s · %d · %s\n", group.name, task.ID, safeText(task.Title))
			}
		}
	}
	if m.task != nil {
		fmt.Fprintf(&b, "Task %d · %s · %s · %s\n", m.task.ID, safeText(m.task.Lifecycle), safeText(m.task.Activity), safeText(m.task.Group))
		if m.task.Writer != nil {
			claim := "unclaimed"
			if m.task.Writer.Claimed {
				claim = "claimed"
			}
			fmt.Fprintf(&b, "Writer %s · %s\n", safeText(m.task.Writer.Address), claim)
		}
		for _, intent := range m.task.Intents {
			fmt.Fprintf(&b, "Launch %s · %s\n", safeText(intent.State), safeText(intent.Outcome))
		}
		for _, report := range m.task.Reports {
			fmt.Fprintf(&b, "Report %s · %s\n", safeText(report.Kind), safeText(report.Content))
		}
		if m.task.Selection != nil {
			fmt.Fprintf(&b, "Selection %s\n", safeText(m.task.Selection.Text))
			if m.task.Selection.ReservationState != "" {
				fmt.Fprintf(&b, "Admission %s · %s\n", safeText(m.task.Selection.ReservationState), safeText(m.task.Selection.Coordination))
			}
		}
	}
	if m.screen != "" {
		fmt.Fprintf(&b, "Screen\n%s\n", safeText(m.screen))
	}
	for _, project := range m.projects {
		fmt.Fprintf(&b, "Project %s · revision %d · %s\n", safeText(project.Name), project.Revision, safeText(project.Root))
	}
	for _, source := range m.skills {
		fmt.Fprintf(&b, "Skill %s · scope %s · root %s · source revision %d · hash %s\n", safeText(source.Name), safeText(source.Scope), safeText(source.Root), source.Revision, safeText(source.ContentHash))
	}
	if m.skill != nil {
		fmt.Fprintf(&b, "Skill %s · content version %s\n%s\n", safeText(m.skill.Source.Name), m.skill.Version, safeText(m.skill.Content))
	}
	if m.view != nil {
		fmt.Fprintf(&b, "View %s (revision %d)\n", safeText(m.view.Name), m.view.Revision)
		for _, r := range m.results {
			fmt.Fprintf(&b, "\nResult %d · %s · origin %s\n%s\n", r.ID, safeText(r.Kind), safeText(r.Origin), safeText(r.Content))
			if r.ArtifactPath != "" {
				fmt.Fprintf(&b, "Artifact owned by %s: %s (not a local download)\n", safeText(r.ArtifactHost), safeText(r.ArtifactPath))
			}
		}
	}
	engineStatus := "engine not configured"
	if m.engineConfigured {
		engineStatus = "engine configured"
	}
	if m.threadID != 0 {
		fmt.Fprintf(&b, "Thread %d · revision %d (%s)\n", m.threadID, m.threadRevision, engineStatus)
	} else {
		fmt.Fprintf(&b, "New Thread (%s)\n", engineStatus)
	}
	for _, message := range m.messages {
		fmt.Fprintf(&b, "\n%s\n", safeText(message.Text))
		for _, attempt := range m.attempts {
			if attempt.MessageID == message.ID {
				fmt.Fprintf(&b, "Attempt: %s\n", attempt.State)
				if attempt.Text != "" {
					fmt.Fprintf(&b, "Assistant: %s\n", safeText(attempt.Text))
				}
			}
		}
	}
	for _, routine := range m.routines {
		renderRoutineSummary(&b, routine)
	}
	if m.routine != nil {
		renderRoutineDetail(&b, *m.routine)
	}
	renderRoutinePreview(&b, m.routinePreview)
	if m.routineRun != nil {
		renderRoutineRunDetail(&b, *m.routineRun)
	}
	for _, connection := range m.connections {
		fmt.Fprintf(&b, "Connection %s · %s · %s · %s\n", safeText(connection.ConnectionID), safeText(connection.Provider), safeText(connection.Status), safeText(connection.AccountLabel))
	}
	for _, question := range m.questions {
		fmt.Fprintf(&b, "Provider question %s · %s · %s · choices %s\n", safeText(question.QuestionID), safeText(question.State), safeText(question.ProviderAction), safeText(strings.Join(question.Choices, ",")))
		fmt.Fprintf(&b, "Provider request %s · version %d · expires %s\n", safeText(question.ProviderRequestID), question.ProviderRequestVersion, questionExpiryText(question.ExpiresAt))
		if question.OriginatingRunID != 0 {
			fmt.Fprintf(&b, "Originating task %d · run %d · step %d\n", question.OriginatingTaskID, question.OriginatingRunID, question.OriginatingStepID)
		}
		fmt.Fprintf(&b, "Answer command %s\n", safeText(providerQuestionAnswerCommand(question)))
		fmt.Fprintf(&b, "Target %s\n", safeText(question.Target.String()))
		if len(question.PriorCompletedStepReceipts) != 0 {
			fmt.Fprintf(&b, "Prior completed steps %s\n", safeText(question.PriorCompletedStepReceipts.String()))
		}
		if question.ContinuationRef != "" {
			fmt.Fprintf(&b, "Continuation %s\n", safeText(question.ContinuationRef))
		}
	}
	if m.memoryItem != nil {
		item := m.memoryItem
		fmt.Fprintf(&b, "\nMemory %s · scope %s · revision %d · hash %s\n", safeText(item.Name), safeText(item.Scope), item.Revision, safeText(item.ContentHash))
		if item.ProjectRoot != "" {
			fmt.Fprintf(&b, "Project %s · location %s\n", safeText(item.ProjectRoot), safeText(item.Location))
		}
		fmt.Fprintf(&b, "Updated by %s · origin %s · at %d · request %s\n%s\n", safeText(item.UpdatedBy), safeText(item.Origin), item.UpdatedAt, safeText(item.LastRequestID), safeText(item.Content))
	}
	for _, item := range m.memory {
		fmt.Fprintf(&b, "\nMemory %s · scope %s · revision %d: %s\n", safeText(item.Name), safeText(item.Scope), item.Revision, safeText(item.Content))
	}
	for _, view := range m.views {
		fmt.Fprintf(&b, "View %s · revision %d · title %s · actions %s\n", safeText(view.Name), view.Revision, safeText(view.Title), safeText(strings.Join(view.Spec.Actions, ",")))
	}
	if m.view != nil {
		fmt.Fprintf(&b, "View spec %s · revision %d · updated by %s at %d\n", safeText(m.view.Name), m.view.Revision, safeText(m.view.UpdatedBy), m.view.UpdatedAt)
	}
	if m.viewEvaluation != nil {
		for _, section := range m.viewEvaluation.Sections {
			fmt.Fprintf(&b, "View section %s · %s\n", safeText(section.Source), safeText(section.Title))
			for _, row := range section.Rows {
				cells := make([]string, 0, len(section.Columns))
				for _, column := range section.Columns {
					cells = append(cells, column+"="+safeText(formatViewCell(row[column])))
				}
				fmt.Fprintf(&b, "  %s\n", strings.Join(cells, " · "))
			}
		}
	}
	if m.resultInspection != nil {
		inspection := m.resultInspection
		fmt.Fprintf(&b, "Result inspection %d · %s · %s · revision %d\n", inspection.Result.ID, safeText(inspection.Result.Kind), safeText(inspection.Result.EvidenceClass), inspection.Result.Revision)
		fmt.Fprintf(&b, "Task %d · attempt %d · worker intent %d · produced by %s at %d\n", inspection.Result.TaskID, inspection.Result.AttemptID, inspection.Result.WorkIntentID, safeText(inspection.Result.ProducedBy), inspection.Result.ProducedAt)
		for _, check := range inspection.Result.Checks {
			fmt.Fprintf(&b, "Check %s · %s · %s\n", safeText(check.Name), safeText(check.Status), safeText(check.Summary))
		}
		for _, ref := range inspection.Result.SourceRefs {
			fmt.Fprintf(&b, "Source %s:%d · %s · %s\n", safeText(ref.Path), ref.Line, safeText(ref.Commit), safeText(ref.URL))
		}
		if inspection.Result.ArtifactPath != "" {
			fmt.Fprintf(&b, "Artifact %s · %s · %s · %d bytes\n", safeText(inspection.Result.ArtifactHost), safeText(inspection.Result.ArtifactPath), safeText(inspection.ArtifactLocation), inspection.ArtifactSizeBytes)
		}
		if inspection.ArtifactPreviewError != "" {
			fmt.Fprintf(&b, "Artifact preview: %s\n", safeText(inspection.ArtifactPreviewError))
		}
		fmt.Fprintf(&b, "%s\n", safeText(inspection.Result.Content))
	}
	if m.resultExport != nil {
		fmt.Fprintf(&b, "Result export\n%s\n", safeText(m.resultExport.Text))
	}
	for _, source := range m.servedSources {
		fmt.Fprintf(&b, "Served %s %s · scope %s · revision %d · hash %s\n", safeText(source.SourceType), safeText(source.Name), safeText(source.Scope), source.Revision, safeText(source.ContentHash))
	}
	shortcut := m.ctrlRShortcut()
	keys := "Enter send · PgUp/PgDn history · Ctrl+X cancel"
	if shortcut != "" {
		keys += " · " + shortcut
	}
	footer := m.input.View() + "\n" + keys + " · Esc detach · /help"
	if id := m.continuableAttempt(); id != 0 {
		footer = fmt.Sprintf("Attempt %d has an unknown outcome. Continuing may repeat external effects.\n", id)
		if m.width < 70 || m.height < 6 || lipgloss.Width("Sum · "+safeText(m.space)) > m.width {
			footer += "Resize the terminal to continue explicitly."
		} else {
			footer += "Ctrl+E continues explicitly · PgUp/PgDn history · Esc detaches"
		}
		if shortcut != "" {
			footer += "\n" + shortcut
		}
	}
	if m.busy {
		footer += "\nWaiting for host…"
	}
	if m.notice != "" {
		footer += "\n" + safeText(m.notice)
	}
	if m.width > 0 {
		footer = lipgloss.Wrap(footer, max(1, m.width-1), "")
	}
	if m.height > 0 && m.width > 0 {
		bodyLines := strings.Split(lipgloss.Wrap(strings.TrimSuffix(b.String(), "\n"), max(1, m.width-1), ""), "\n")
		footerLines := strings.Split(footer, "\n")
		if len(footerLines) >= m.height {
			footerLines = footerLines[:max(0, m.height-1)]
		}
		available := max(0, m.height-len(footerLines))
		end := max(min(available, len(bodyLines)), len(bodyLines)-m.scroll)
		start := max(0, end-available)
		return tea.NewView(strings.Join(append(bodyLines[start:end], footerLines...), "\n"))
	}
	return tea.NewView(b.String() + footer)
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
