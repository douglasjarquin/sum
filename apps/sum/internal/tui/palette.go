package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

type paletteAction struct {
	id     string
	title  string
	detail string
	run    func(model) (model, tea.Cmd)
}

func surfaceOrder() []string {
	return []string{"Thread", "Tasks", "Routines", "Connections", "Usage", "Results", "Memory", "Skills", "Views"}
}

func (m model) paletteActions() []paletteAction {
	actions := make([]paletteAction, 0, 24)
	for _, surface := range surfaceOrder() {
		name := surface
		actions = append(actions, paletteAction{
			id:     "surface." + strings.ToLower(name),
			title:  "Open " + name,
			detail: "surface",
			run: func(m model) (model, tea.Cmd) {
				return m.gotoSurface(name)
			},
		})
	}
	actions = append(actions,
		paletteAction{id: "refresh", title: "Refresh host projection", detail: "snapshot and open surface", run: func(m model) (model, tea.Cmd) {
			return m, tea.Batch(m.snapshot(), m.surfaceReadCommand())
		}},
		paletteAction{id: "editor", title: "Edit draft in external editor", detail: "$VISUAL or $EDITOR", run: func(m model) (model, tea.Cmd) {
			return m.openComposerEditor()
		}},
	)
	if id := m.continuableAttempt(); id != 0 {
		actions = append(actions, paletteAction{id: "attempt.continue", title: fmt.Sprintf("Continue uncertain attempt #%d", id), detail: "asks to confirm; may repeat external effects", run: func(m model) (model, tea.Cmd) {
			return m.confirmContinuation()
		}})
	}
	for _, project := range m.projects {
		root := project.Root
		name := project.Name
		actions = append(actions, paletteAction{id: "project." + name, title: "Select project " + name, detail: root, run: func(m model) (model, tea.Cmd) {
			m.activeProject = root
			m = m.reconcileSelections()
			return m, m.surfaceReadCommand()
		}})
	}
	switch m.surface {
	case "Tasks":
		actions = append(actions,
			m.taskPaletteAction("task.queue", "Queue focused task", "queue-task"),
			m.taskPaletteAction("task.start", "Start focused task", "start-task"),
			m.taskPaletteAction("task.park", "Park focused task", "park-task"),
			m.taskPaletteAction("task.resume", "Resume focused task", "resume-task"),
			m.taskPaletteAction("task.cancel", "Cancel focused task", "cancel-task"),
			paletteAction{id: "task.close", title: "Prepare guarded close command", detail: "composer /task-close", run: func(m model) (model, tea.Cmd) {
				return m.prepareCloseTask()
			}},
			paletteAction{id: "task.attach", title: "Attach focused worker", detail: "verified HC handoff", run: func(m model) (model, tea.Cmd) {
				return m.attachSelectedTask()
			}},
			paletteAction{id: "task.reply", title: "Reply to focused task", detail: "sets reply target", run: func(m model) (model, tea.Cmd) {
				return m.replyToSelectedTask()
			}},
			paletteAction{id: "task.answer", title: "Answer focused waiting decision", detail: "sets reply target", run: func(m model) (model, tea.Cmd) {
				return m.replyToSelectedTaskDecision()
			}},
		)
	case "Results":
		actions = append(actions,
			paletteAction{id: "result.inspect", title: "Inspect focused result", detail: "inspect-result", run: func(m model) (model, tea.Cmd) { return m.inspectSelectedResult() }},
			paletteAction{id: "result.export", title: "Export focused result", detail: "export-result", run: func(m model) (model, tea.Cmd) { return m.exportSelectedResult() }},
		)
	case "Memory":
		actions = append(actions,
			paletteAction{id: "memory.inspect", title: "Inspect focused memory", detail: "exact scope and revision", run: func(m model) (model, tea.Cmd) { return m.inspectSelectedMemory() }},
			paletteAction{id: "memory.edit", title: "Edit focused memory externally", detail: "optimistic revision check", run: func(m model) (model, tea.Cmd) { return m.editSelectedMemory() }},
		)
	case "Skills":
		actions = append(actions,
			paletteAction{id: "skill.read", title: "Read focused skill", detail: "read-skill", run: func(m model) (model, tea.Cmd) { return m.readSelectedSkill() }},
			paletteAction{id: "skill.edit", title: "Edit focused skill externally", detail: "optimistic revision and content version", run: func(m model) (model, tea.Cmd) { return m.editSelectedSkill() }},
		)
	case "Views":
		actions = append(actions,
			paletteAction{id: "view.evaluate", title: "Evaluate focused view", detail: "evaluate-view", run: func(m model) (model, tea.Cmd) { return m.evaluateSelectedView() }},
			paletteAction{id: "view.action", title: "Invoke selected declared view action", detail: "focused evaluated row", run: func(m model) (model, tea.Cmd) { return m.invokeSelectedViewAction() }},
		)
	case "Connections":
		actions = append(actions,
			paletteAction{id: "connection.inspect", title: "Inspect focused connection", detail: "connection and grants", run: func(m model) (model, tea.Cmd) { return m.inspectSelectedConnection() }},
			paletteAction{id: "connection.pause", title: "Pause focused connection", detail: "pause-connection", run: func(m model) (model, tea.Cmd) { return m.pauseResumeSelectedConnection(true) }},
			paletteAction{id: "connection.resume", title: "Resume focused connection", detail: "resume-connection", run: func(m model) (model, tea.Cmd) { return m.pauseResumeSelectedConnection(false) }},
			paletteAction{id: "question.allow", title: "Allow focused provider question", detail: "exact request version", run: func(m model) (model, tea.Cmd) { return m.settleSelectedQuestion("allow") }},
			paletteAction{id: "question.decline", title: "Decline focused provider question", detail: "exact request version", run: func(m model) (model, tea.Cmd) { return m.settleSelectedQuestion("decline") }},
		)
	case "Routines":
		actions = append(actions,
			paletteAction{id: "routine.inspect", title: "Inspect focused routine", detail: "routine-inspect", run: func(m model) (model, tea.Cmd) { return m.inspectSelectedRoutine() }},
			paletteAction{id: "routine.run", title: "Run focused routine now", detail: "stable manual request", run: func(m model) (model, tea.Cmd) { return m.runSelectedRoutine() }},
			paletteAction{id: "routine.pause", title: "Pause focused routine", detail: "exact revision", run: func(m model) (model, tea.Cmd) { return m.pauseResumeSelectedRoutine(true) }},
			paletteAction{id: "routine.resume", title: "Resume focused routine", detail: "exact revision", run: func(m model) (model, tea.Cmd) { return m.pauseResumeSelectedRoutine(false) }},
		)
	}
	return actions
}

func (m model) taskPaletteAction(id, title, command string) paletteAction {
	return paletteAction{id: id, title: title, detail: command, run: func(m model) (model, tea.Cmd) {
		return m.mutateSelectedTask(command)
	}}
}

func filteredPaletteActions(actions []paletteAction, query string) []paletteAction {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return actions
	}
	filtered := make([]paletteAction, 0, len(actions))
	for _, action := range actions {
		text := strings.ToLower(action.id + " " + action.title + " " + action.detail)
		if strings.Contains(text, query) {
			filtered = append(filtered, action)
		}
	}
	return filtered
}

func (m model) handlePaletteKey(msg tea.KeyPressMsg) (model, tea.Cmd) {
	actions := filteredPaletteActions(m.paletteActions(), m.paletteQuery)
	switch msg.String() {
	case "esc", "ctrl+p":
		m.paletteOpen = false
		m.paletteQuery = ""
		m.paletteIndex = 0
		return m, nil
	case "up", "ctrl+k":
		if m.paletteIndex > 0 {
			m.paletteIndex--
		}
		return m, nil
	case "down", "ctrl+j":
		if m.paletteIndex+1 < len(actions) {
			m.paletteIndex++
		}
		return m, nil
	case "enter":
		if len(actions) == 0 {
			m.notice = "No palette action matches"
			return m, nil
		}
		action := actions[min(m.paletteIndex, len(actions)-1)]
		m.paletteOpen = false
		m.paletteQuery = ""
		m.paletteIndex = 0
		return action.run(m)
	case "backspace", "ctrl+h":
		runes := []rune(m.paletteQuery)
		if len(runes) > 0 {
			m.paletteQuery = string(runes[:len(runes)-1])
			m.paletteIndex = 0
		}
		return m, nil
	default:
		if msg.Text != "" {
			m.paletteQuery += msg.Text
			m.paletteIndex = 0
		}
		return m, nil
	}
}

func (m model) renderPalette(width, height int) []string {
	actions := filteredPaletteActions(m.paletteActions(), m.paletteQuery)
	lines := []string{"Command palette · filter: " + m.paletteQuery}
	if len(actions) == 0 {
		lines = append(lines, "  no matching action")
	}
	limit := min(len(actions), max(1, height-2))
	selected := min(m.paletteIndex, max(0, len(actions)-1))
	start := 0
	if selected >= limit {
		start = selected - limit + 1
	}
	for index := start; index < min(len(actions), start+limit); index++ {
		action := actions[index]
		mark := "  "
		if index == selected {
			mark = "> "
		}
		line := mark + action.title
		if action.detail != "" {
			line += " · " + action.detail
		}
		lines = append(lines, ansi.Truncate(line, width, "…"))
	}
	lines = append(lines, "Enter run · Type filter · Esc close")
	return lines
}
