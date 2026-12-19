package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/douglasjarquin/sum/apps/sum/internal/route"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func (m model) View() tea.View {
	m.ensureComposer()
	width := m.width
	height := m.height
	if width <= 0 && height <= 0 {
		width = 1000
		height = 1000
	}
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}
	m.sizeComposer()
	headerCount := 3
	if height < 10 {
		headerCount = 1
	} else if height < 14 {
		headerCount = 2
	}
	composerCount := composerHeight(height)
	footerLines := m.renderFooter(width)
	footerCount := len(footerLines)
	bodyCount := max(0, height-headerCount-composerCount-footerCount)
	header := fitLineCount(m.renderHeader(width, height), headerCount, width)
	body := fitLineCount(m.visibleBody(width, bodyCount), bodyCount, width)
	composer := fitLineCount(strings.Split(strings.TrimSuffix(m.input.View(), "\n"), "\n"), composerCount, width)
	footer := fitLineCount(footerLines, footerCount, width)
	lines := make([]string, 0, height)
	lines = append(lines, header...)
	lines = append(lines, body...)
	lines = append(lines, composer...)
	lines = append(lines, footer...)
	lines = fitLineCount(lines, height, width)
	view := tea.NewView(strings.Join(lines, "\n"))
	view.AltScreen = true
	view.ReportFocus = true
	view.DisableBracketedPasteMode = false
	view.WindowTitle = "Sum · " + m.space
	return view
}

func (m model) bodyHeight() int {
	height := m.height
	if height <= 0 {
		height = 24
	}
	headerCount := 3
	if height < 10 {
		headerCount = 1
	} else if height < 14 {
		headerCount = 2
	}
	width := m.width
	if width <= 0 {
		width = 80
	}
	return max(0, height-headerCount-composerHeight(height)-len(m.renderFooter(width)))
}

func fitLineCount(lines []string, count, width int) []string {
	if count <= 0 {
		return []string{}
	}
	limit := width - 1
	if limit < 1 {
		limit = 1
	}
	fit := make([]string, 0, count)
	for _, line := range lines {
		if len(fit) == count {
			break
		}
		fit = append(fit, ansi.Truncate(line, limit, "…"))
	}
	for len(fit) < count {
		fit = append(fit, "")
	}
	return fit
}

func appendWrapped(lines []string, text string, width int) []string {
	for _, part := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if part == "" {
			lines = append(lines, "")
			continue
		}
		wrapped := lipgloss.Wrap(part, max(1, width-1), "")
		lines = append(lines, strings.Split(wrapped, "\n")...)
	}
	return lines
}

func truncateCell(text string, width int) string {
	if width <= 1 {
		return ""
	}
	return ansi.Truncate(text, width, "…")
}

func padCell(text string, width int) string {
	text = truncateCell(text, width)
	padding := width - lipgloss.Width(text)
	if padding > 0 {
		text += strings.Repeat(" ", padding)
	}
	return text
}

func (m model) connectionStateText() string {
	if m.disconnectSeen || (m.everConnected && !m.connected) {
		return "OFFLINE"
	}
	if !m.everConnected {
		return "connecting"
	}
	return "connected"
}

func fitHeaderText(text string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(text, width, "…")
}

func fitHeaderTail(text string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(text) <= width {
		return text
	}
	if width == 1 {
		return "…"
	}
	return ansi.TruncateLeft(text, lipgloss.Width(text)-width+1, "…")
}

func condensedReplyTarget(target replyTarget, width int) string {
	if width <= 0 {
		return ""
	}
	full := target.String()
	if lipgloss.Width(full) <= width {
		return full
	}
	if target.kind == replyProviderQuestion {
		prefix := "Provider Question "
		suffix := " (v" + strconv.FormatInt(target.providerRequestVersion, 10) + ")"
		available := width - lipgloss.Width(prefix) - lipgloss.Width(suffix)
		if available > 0 {
			return prefix + fitHeaderText(target.questionID, available) + suffix
		}
	}
	return fitHeaderText(full, width)
}

func headerFirstLine(width int, space, host, state string) string {
	limit := max(1, width-1)
	space = safeText(space)
	if space == "" {
		space = "unknown"
	}
	host = safeText(host)
	if host == "" {
		host = "host unknown"
	}
	prefix := "Sum · space " + space + " · host "
	suffix := " · " + state
	available := limit - lipgloss.Width(prefix) - lipgloss.Width(suffix)
	if available >= 1 {
		return prefix + fitHeaderTail(host, available) + suffix
	}
	// The state says what the client is waiting for, so the space and host
	// give way to it first.
	if room := limit - lipgloss.Width(suffix); room >= 1 {
		return fitHeaderText(prefix+host, room) + suffix
	}
	return fitHeaderText(prefix+host+suffix, limit)
}

func headerSecondLine(width int, project string, replyTarget replyTarget, focus string, sequence int64) string {
	limit := max(1, width-1)
	project = safeText(project)
	if project == "" {
		project = "none"
	}
	target := safeText(replyTarget.String())
	if target == "" {
		target = "Thread"
	}
	tail := " · focus " + focus + " · seq " + strconv.FormatInt(sequence, 10)
	reply := " · Reply to " + target
	available := limit - lipgloss.Width("Project ") - lipgloss.Width(reply) - lipgloss.Width(tail)
	if available < 4 {
		excess := 4 - available
		targetWidth := max(4, lipgloss.Width(target)-excess)
		target = condensedReplyTarget(replyTarget, targetWidth)
		reply = " · Reply to " + target
		available = limit - lipgloss.Width("Project ") - lipgloss.Width(reply) - lipgloss.Width(tail)
	}
	if available >= 1 {
		return "Project " + fitHeaderText(project, available) + reply + tail
	}
	return fitHeaderText("Project "+project+reply+tail, limit)
}

func (m model) renderHeader(width, height int) []string {
	host := m.socket
	if width < 100 {
		host = filepath.Base(m.socket)
	}
	project := "none"
	for _, item := range m.projects {
		if item.Root == m.activeProject {
			project = item.Name + " (" + item.Root + ")"
			break
		}
	}
	state := m.connectionStateText()
	if m.pending != nil {
		state += " · mutation unacknowledged"
	} else if m.detachedMutation != "" {
		state += " · mutation acknowledgment unknown"
	} else if m.busy {
		state += " · host request in flight"
	}
	if m.reads.typedPending() {
		state += " · read pending"
	}
	focus := "composer"
	if m.bodyFocus {
		focus = "body"
	}
	first := headerFirstLine(width, m.space, host, state)
	second := headerSecondLine(width, project, m.replyTarget, focus, m.sequence)
	if height < 10 {
		return []string{first + " · " + second}
	}
	if height < 14 {
		return []string{first, second}
	}
	third := ""
	if width < 110 {
		third = "Surface [" + m.surface + "] · Ctrl+O cycles"
	} else {
		nav := make([]string, 0, len(surfaceOrder()))
		for _, surface := range surfaceOrder() {
			if surface == m.surface {
				nav = append(nav, "["+surface+"]")
			} else {
				nav = append(nav, surface)
			}
		}
		third = strings.Join(nav, " ")
	}
	return []string{first, second, third}
}

// escHint names what Esc does outside the palette: the ordinary TUI detaches
// and its host keeps running, while the development TUI exits and its
// private host stops with it, interrupting running work.
func (m model) escHint() string {
	if m.development {
		return "Esc exit and stop host"
	}
	return "Esc detach"
}

func (m model) renderFooter(width int) []string {
	notice := m.fitNoticeRow()
	send := "Enter send"
	if m.paletteEnterHeld {
		send = "Ctrl+S send (Enter after another key)"
	}
	keys := send + " · Ctrl+J newline · Ctrl+P palette · Tab focus · Ctrl+O surface · PgUp/PgDn history · /help · " + m.escHint()
	shortcut := m.ctrlRShortcut()
	if shortcut != "" && width >= 50 {
		keys = send + " · " + shortcut + " · Ctrl+J newline · Ctrl+P palette · Tab focus · Ctrl+O surface · /help · " + m.escHint()
	}
	if m.development {
		keys = "F5 reload · " + keys
	}
	// The typed reads a loss dropped are named on a row of their own, so
	// the notice row keeps whatever an answer, a change's failure, or a
	// recovery warning wrote (rule 8).
	if dropped := m.reads.droppedRow(max(1, width-1)); dropped != "" {
		return []string{notice, dropped, keys}
	}
	return []string{notice, keys}
}

func (m model) visibleBody(width, count int) []string {
	if count <= 0 {
		return []string{}
	}
	lines := m.renderSurface(width)
	if m.paletteOpen {
		lines = m.renderPalette(width, count)
	}
	if m.offlineBannerNeeded() {
		lines = append([]string{"OFFLINE - host unreachable; mutations are not host-acknowledged"}, lines...)
	}
	if width < 50 {
		if shortcut := m.ctrlRShortcut(); shortcut != "" {
			lines = append(lines, shortcut)
		}
	}
	// A returned identity awaiting confirmation stays at the foot of every
	// surface, wrapped, until it is settled.
	lines = append(lines, m.renderIdentityConfirmation(width)...)
	effectiveScroll := min(m.scroll, max(0, len(lines)-count))
	end := len(lines) - effectiveScroll
	if end < 0 {
		end = 0
	}
	if end > len(lines) {
		end = len(lines)
	}
	start := end - count
	if start < 0 {
		start = 0
	}
	return lines[start:end]
}

func (m model) offlineBannerNeeded() bool {
	return m.disconnectSeen || (m.everConnected && !m.connected)
}

func (m model) renderSurface(width int) []string {
	switch m.surface {
	case "Tasks":
		return m.renderTasks(width)
	case "Routines":
		return m.renderRoutines(width)
	case "Connections":
		return m.renderConnections(width)
	case "Usage":
		return m.renderUsage(width)
	case "Results":
		return m.renderResults(width)
	case "Memory":
		return m.renderMemory(width)
	case "Skills":
		return m.renderSkills(width)
	case "Views":
		return m.renderViews(width)
	default:
		return m.renderThread(width)
	}
}

// attemptsHelp names the continuation command with the real attempt number when one is awaiting continuation.
func (m model) attemptsHelp() string {
	command := "send /attempt-continue N to continue uncertain attempt N"
	if id := m.continuableAttempt(); id != 0 {
		command = fmt.Sprintf("send /attempt-continue %d to continue uncertain attempt #%d", id, id)
	}
	return "Attempts: " + command + " (may repeat external effects) · Ctrl+X cancel pending attempt"
}

func (m model) renderThread(width int) []string {
	lines := []string{}
	if m.help {
		for _, line := range []string{
			"Keys: Enter submit · Ctrl+J or Alt+Enter newline · Ctrl+S submit · Ctrl+E editor · Ctrl+P or : palette",
			m.attemptsHelp(),
			"Focus: Tab composer/body · Ctrl+O next surface · j/k or arrows select · PgUp/PgDn scroll · " + m.escHint(),
			"Tasks: h/l group · q queue · s start · p park · u resume · x cancel · a attach · c close draft · t reply · d answer",
			"Results: Enter inspect · e export · Memory/Skills: Enter inspect/read · e external edit",
			"Views: h/l select view · Enter evaluate · j/k row · [/] action · v invoke",
			"Connections: p pause · u resume · y allow question · n decline · t targeted reply · [/] select question",
			"Routines: Enter inspect · r run · p pause · u resume · Decisions: Ctrl+Y accept · Ctrl+N reject",
		} {
			lines = appendWrapped(lines, line, width)
		}
		return lines
	}
	lines = append(lines, m.renderLegacyProjections(width)...)
	if decision := m.currentMemoryDecision(); decision != nil {
		lines = append(lines, fmt.Sprintf("Waiting on you: Memory decision #%d rev %d · target rev %d · %s", decision.ID, decision.Revision, decision.TargetRevision, safeText(decision.Name)))
		pages := m.decisionPages()
		if len(pages) > 0 {
			page := min(m.decisionPage, len(pages)-1)
			lines = append(lines, strings.Split(pages[page], "\n")...)
			if len(pages) > 1 {
				lines = append(lines, fmt.Sprintf("Decision page %d/%d · Down/Up pages", page+1, len(pages)))
			}
		} else {
			lines = appendWrapped(lines, safeText(decision.Content), width)
		}
		lines = append(lines, "Ctrl+Y accepts · Ctrl+N rejects")
	}
	for _, message := range m.messages {
		lines = appendWrapped(lines, "You #"+strconv.FormatInt(message.ID, 10)+": "+safeText(message.Text), width)
		for _, attempt := range m.attempts {
			if attempt.MessageID != message.ID {
				continue
			}
			label := fmt.Sprintf("Attempt #%d · %s", attempt.ID, safeText(attempt.State))
			if attempt.Outcome != "" {
				label += " · " + safeText(attempt.Outcome)
			}
			lines = append(lines, label)
			if attempt.Text != "" {
				lines = appendWrapped(lines, safeText(attempt.Text), width)
			}
		}
	}
	if id := m.continuableAttempt(); id != 0 {
		lines = append(lines, fmt.Sprintf("Attempt #%d outcome uncertain: unknown outcome", id))
		lines = append(lines, continuationWarning)
		if m.compactContinuation() {
			lines = append(lines, "Resize the terminal to continue explicitly.")
		} else {
			lines = appendWrapped(lines, continuationHint(id), width)
		}
	}
	if len(m.messages) == 0 {
		lines = append(lines, "No thread events yet")
	}
	return lines
}

func (m model) renderLegacyProjections(width int) []string {
	lines := []string{}
	if m.board != nil && len(allBoardTasks(m.board)) != 0 {
		lines = append(lines, "Board")
		for _, group := range []struct {
			name  string
			tasks []store.WorkTask
		}{
			{"Waiting on you", m.board.Waiting}, {"Backlog", m.board.Backlog}, {"Queued", m.board.Queued}, {"Working", m.board.Working}, {"Done", m.board.Done}, {"History", m.board.History},
		} {
			for _, task := range group.tasks {
				lines = append(lines, fmt.Sprintf("%s · %d · %s", group.name, task.ID, safeText(task.Title)))
			}
		}
	}
	if m.task != nil {
		lines = append(lines, fmt.Sprintf("Task %d · %s · %s · %s", m.task.ID, safeText(m.task.Lifecycle), safeText(m.task.Activity), safeText(m.task.Group)))
		if m.task.Writer != nil {
			claim := "unclaimed"
			if m.task.Writer.Claimed {
				claim = "claimed"
			}
			lines = append(lines, fmt.Sprintf("Writer %s · %s", safeText(m.task.Writer.Address), claim))
		}
		for _, intent := range m.task.Intents {
			lines = append(lines, fmt.Sprintf("Launch %s · %s", safeText(intent.State), safeText(intent.Outcome)))
		}
		for _, report := range m.task.Reports {
			lines = appendWrapped(lines, fmt.Sprintf("Report %s · %s", safeText(report.Kind), safeText(report.Content)), width)
		}
		if m.task.Selection != nil {
			lines = appendWrapped(lines, "Selection "+safeText(m.task.Selection.Text), width)
			if m.task.Selection.ReservationState != "" {
				lines = append(lines, fmt.Sprintf("Admission %s · %s", safeText(m.task.Selection.ReservationState), safeText(m.task.Selection.Coordination)))
			}
		}
	}
	if m.screen != "" {
		lines = append(lines, "Screen")
		lines = appendWrapped(lines, safeText(m.screen), width)
	}
	for _, project := range m.projects {
		lines = append(lines, fmt.Sprintf("Project %s · revision %d · %s", safeText(project.Name), project.Revision, safeText(project.Root)))
	}
	for _, source := range m.skills {
		lines = append(lines, fmt.Sprintf("Skill %s · scope %s · root %s · source revision %d · hash %s", safeText(source.Name), safeText(source.Scope), safeText(source.Root), source.Revision, safeText(source.ContentHash)))
	}
	if m.skill != nil {
		lines = append(lines, fmt.Sprintf("Skill %s · content version %s", safeText(m.skill.Source.Name), safeText(m.skill.Version)))
		lines = appendWrapped(lines, safeText(m.skill.Content), width)
	}
	lines = append(lines, m.resultsHeading()...)
	if m.resultsFrom != nil {
		for _, result := range m.results {
			lines = append(lines, fmt.Sprintf("Result %d · %s · origin %s", result.ID, safeText(result.Kind), safeText(result.Origin)))
			lines = appendWrapped(lines, safeText(result.Content), width)
			if result.ArtifactPath != "" {
				location := resultArtifactLocation(result.ArtifactHost)
				if location == "host_local" {
					lines = append(lines, fmt.Sprintf("Artifact host-local on %s: %s", safeText(result.ArtifactHost), safeText(result.ArtifactPath)))
				} else {
					lines = append(lines, fmt.Sprintf("Artifact remote or unknown on %s: %s; not opened as a local path", safeText(result.ArtifactHost), safeText(result.ArtifactPath)))
				}
			}
		}
	}
	engineStatus := "engine not configured"
	if m.engineConfigured {
		engineStatus = "engine configured"
	}
	if m.threadID != 0 {
		lines = append(lines, fmt.Sprintf("Thread %d · revision %d (%s)", m.threadID, m.threadRevision, engineStatus))
	} else {
		lines = append(lines, "New Thread ("+engineStatus+")")
	}
	for _, routine := range m.routines {
		var b strings.Builder
		renderRoutineSummary(&b, routine)
		lines = append(lines, strings.TrimSuffix(b.String(), "\n"))
	}
	if m.routine != nil {
		var b strings.Builder
		renderRoutineDetail(&b, *m.routine)
		for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
			lines = appendWrapped(lines, line, width)
		}
	}
	if len(m.routinePreview) > 0 {
		var b strings.Builder
		renderRoutinePreview(&b, m.routinePreview)
		lines = append(lines, strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")...)
	}
	if m.routineRun != nil {
		var b strings.Builder
		renderRoutineRunDetail(&b, *m.routineRun)
		for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
			lines = appendWrapped(lines, line, width)
		}
	}
	if m.reads.rowsFailed && len(m.connections) > 0 {
		lines = append(lines, staleRows)
	}
	for _, connection := range m.connections {
		lines = append(lines, fmt.Sprintf("Connection %s · %s · %s · health %s · %s", safeText(connection.ConnectionID), safeText(connection.Provider), safeText(connection.Status), safeText(connection.HealthState), safeText(connection.AccountLabel)))
	}
	for _, question := range m.questions {
		lines = append(lines, fmt.Sprintf("Provider question %s · %s · %s · choices %s", safeText(question.QuestionID), safeText(question.State), safeText(question.ProviderAction), safeText(strings.Join(question.Choices, ","))))
		lines = append(lines, fmt.Sprintf("Provider request %s · version %d · expires %s", safeText(question.ProviderRequestID), question.ProviderRequestVersion, questionExpiryText(question.ExpiresAt)))
		if question.OriginatingRunID != 0 {
			lines = append(lines, fmt.Sprintf("Originating task %d · run %d · step %d", question.OriginatingTaskID, question.OriginatingRunID, question.OriginatingStepID))
		}
		lines = append(lines, "Answer command "+safeText(providerQuestionAnswerCommand(question)))
		lines = append(lines, "Target "+safeText(question.Target.String()))
		if len(question.PriorCompletedStepReceipts) != 0 {
			lines = append(lines, "Prior completed steps "+safeText(question.PriorCompletedStepReceipts.String()))
		}
		if question.ContinuationRef != "" {
			lines = append(lines, "Continuation "+safeText(question.ContinuationRef))
		}
	}
	if m.memoryItem != nil {
		item := m.memoryItem
		lines = append(lines, fmt.Sprintf("Memory %s · scope %s · revision %d · hash %s", safeText(item.Name), safeText(item.Scope), item.Revision, safeText(item.ContentHash)))
		if item.ProjectRoot != "" {
			lines = append(lines, fmt.Sprintf("Project %s · location %s", safeText(item.ProjectRoot), safeText(item.Location)))
		}
		lines = append(lines, fmt.Sprintf("Updated by %s · origin %s · at %d · request %s", safeText(item.UpdatedBy), safeText(item.Origin), item.UpdatedAt, safeText(item.LastRequestID)))
		lines = appendWrapped(lines, safeText(item.Content), width)
	}
	for _, item := range m.memory {
		lines = appendWrapped(lines, fmt.Sprintf("Memory %s · scope %s · revision %d: %s", safeText(item.Name), safeText(item.Scope), item.Revision, safeText(item.Content)), width)
	}
	for _, view := range m.views {
		lines = append(lines, fmt.Sprintf("View %s · revision %d · title %s · actions %s", safeText(view.Name), view.Revision, safeText(view.Title), safeText(strings.Join(view.Spec.Actions, ","))))
	}
	if m.view != nil {
		lines = append(lines, fmt.Sprintf("View spec %s · revision %d · updated by %s at %d", safeText(m.view.Name), m.view.Revision, safeText(m.view.UpdatedBy), m.view.UpdatedAt))
	}
	if m.viewEvaluation != nil {
		for _, section := range m.viewEvaluation.Sections {
			lines = append(lines, fmt.Sprintf("View section %s · %s", safeText(section.Source), safeText(section.Title)))
			for _, row := range section.Rows {
				cells := make([]string, 0, len(section.Columns))
				for _, column := range section.Columns {
					cells = append(cells, column+"="+safeText(formatViewCell(row[column])))
				}
				lines = append(lines, "  "+strings.Join(cells, " · "))
			}
		}
	}
	if m.resultInspection != nil {
		inspection := m.resultInspection
		lines = append(lines, fmt.Sprintf("Result inspection %d · %s · %s · revision %d", inspection.Result.ID, safeText(inspection.Result.Kind), safeText(inspection.Result.EvidenceClass), inspection.Result.Revision))
		lines = append(lines, fmt.Sprintf("Task %d · attempt %d · worker intent %d · produced by %s at %d", inspection.Result.TaskID, inspection.Result.AttemptID, inspection.Result.WorkIntentID, safeText(inspection.Result.ProducedBy), inspection.Result.ProducedAt))
		for _, check := range inspection.Result.Checks {
			lines = append(lines, fmt.Sprintf("Check %s · %s · %s", safeText(check.Name), safeText(check.Status), safeText(check.Summary)))
		}
		for _, ref := range inspection.Result.SourceRefs {
			lines = append(lines, fmt.Sprintf("Source %s:%d · %s · %s", safeText(ref.Path), ref.Line, safeText(ref.Commit), safeText(ref.URL)))
		}
		if inspection.Result.ArtifactPath != "" {
			lines = append(lines, fmt.Sprintf("Artifact %s · %s · %s · %d bytes", safeText(inspection.Result.ArtifactHost), safeText(inspection.Result.ArtifactPath), safeText(inspection.ArtifactLocation), inspection.ArtifactSizeBytes))
		}
		if inspection.ArtifactPreviewError != "" {
			lines = append(lines, "Artifact preview: "+safeText(inspection.ArtifactPreviewError))
		}
		lines = appendWrapped(lines, safeText(inspection.Result.Content), width)
	}
	if m.resultExport != nil {
		lines = append(lines, "Result export")
		lines = appendWrapped(lines, safeText(m.resultExport.Text), width)
	}
	for _, source := range m.servedSources {
		lines = append(lines, fmt.Sprintf("Served %s %s · scope %s · revision %d · hash %s · delivery %s · delivered_at %d · handoff %s", safeText(source.SourceType), safeText(source.Name), safeText(source.Scope), source.Revision, safeText(source.ContentHash), safeText(source.DeliveryState), source.DeliveredAt, safeText(source.HandoffRef)))
	}
	return lines
}

func taskStateLabel(task store.WorkTask) string {
	if task.Group == store.GroupWaiting || task.ReadyDecision {
		return "pending-decision"
	}
	if task.Lifecycle == "done" {
		return "done"
	}
	if task.Lifecycle == "dropped" || task.Group == store.GroupHistory {
		return "dropped"
	}
	if task.Blocked || task.Held {
		return "blocked"
	}
	switch task.Activity {
	case "running", "idle", "starting", "interrupted":
		return task.Activity
	}
	if task.Activity != "" {
		return task.Activity
	}
	return task.Lifecycle
}

func taskLine(task store.WorkTask, selected bool) string {
	mark := "  "
	if selected {
		mark = "> "
	}
	facts := []string{fmt.Sprintf("#%d", task.ID), taskStateLabel(task), "lifecycle " + task.Lifecycle, "activity " + task.Activity, "start " + task.StartPolicy}
	if task.Parked {
		facts = append(facts, "parked")
	}
	if task.Held {
		facts = append(facts, "held")
	}
	if task.Blocked {
		facts = append(facts, "blocked")
	}
	if task.Writer != nil {
		writer := "writer"
		if task.Writer.Claimed {
			writer += " claimed"
		}
		facts = append(facts, writer)
	}
	return mark + strings.Join(facts, " · ") + " · " + safeText(task.Title)
}

func taskGroupTitle(group string) string {
	switch group {
	case store.GroupWaiting:
		return "Waiting on you"
	case store.GroupBacklog:
		return "Backlog"
	case store.GroupQueued:
		return "Queued"
	case store.GroupWorking:
		return "Working"
	case store.GroupDone:
		return "Done/Dropped"
	default:
		return group
	}
}

func endAlignedTaskWindow(tasks []store.WorkTask, selectedID int64, capacity int) ([]store.WorkTask, int) {
	if capacity < 1 {
		capacity = 1
	}
	if len(tasks) <= capacity {
		return tasks, 0
	}
	selected := -1
	for index, task := range tasks {
		if task.ID == selectedID {
			selected = index
			break
		}
	}
	if selected < 0 {
		return tasks[:capacity], 0
	}
	end := min(len(tasks), selected+1)
	start := max(0, end-capacity)
	return tasks[start:end], start
}

func (m model) renderTasks(width int) []string {
	if width >= 120 {
		return m.renderTasksWide(width)
	}
	tasks := narrowGroupTasks(m.board, m.taskGroup)
	detail := m.renderSelectedTaskDetail(width)
	capacity := max(1, m.bodyHeight()-len(detail)-2)
	visible, start := endAlignedTaskWindow(tasks, m.selectedTaskID, capacity)
	title := fmt.Sprintf("Tasks · focused group %s (%d) · h/l or [/] switch group", taskGroupTitle(m.taskGroup), len(tasks))
	if len(visible) < len(tasks) {
		title += fmt.Sprintf(" · showing %d-%d", start+1, start+len(visible))
	}
	lines := []string{title}
	if len(tasks) == 0 {
		lines = append(lines, "No tasks in this group")
	}
	for _, task := range visible {
		lines = append(lines, taskLine(task, task.ID == m.selectedTaskID))
	}
	lines = append(lines, detail...)
	return lines
}

func (m model) renderTasksWide(width int) []string {
	detail := m.renderSelectedTaskDetail(width)
	capacity := max(1, (m.bodyHeight()-len(detail)-5)/3)
	lines := []string{"Tasks · Waiting on you is separate · q/s/p/u/x act on focus · a attach · Enter inspect"}
	waitingTasks := []store.WorkTask{}
	if m.board != nil {
		waitingTasks = m.board.Waiting
	}
	waitingVisible, waitingStart := endAlignedTaskWindow(waitingTasks, m.selectedTaskID, capacity)
	waitingTitle := fmt.Sprintf("Waiting on you (%d)", len(waitingTasks))
	if len(waitingVisible) < len(waitingTasks) {
		waitingTitle += fmt.Sprintf(" · showing %d-%d", waitingStart+1, waitingStart+len(waitingVisible))
	}
	waiting := []string{waitingTitle}
	if len(waitingTasks) == 0 {
		waiting = append(waiting, "  none")
	} else {
		for _, task := range waitingVisible {
			waiting = append(waiting, taskLine(task, task.ID == m.selectedTaskID))
		}
	}
	lines = append(lines, waiting...)
	columnWidth := max(20, (width-6)/3)
	groups := []struct {
		name  string
		tasks []store.WorkTask
	}{
		{"Backlog", nil}, {"Queued", nil}, {"Working", nil},
	}
	if m.board != nil {
		groups[0].tasks = m.board.Backlog
		groups[1].tasks = m.board.Queued
		groups[2].tasks = m.board.Working
	}
	windows := make([][]store.WorkTask, len(groups))
	windowStarts := make([]int, len(groups))
	rows := 1
	for index, group := range groups {
		window, start := endAlignedTaskWindow(group.tasks, m.selectedTaskID, capacity)
		windows[index] = window
		windowStarts[index] = start
		rows = max(rows, len(window)+1)
	}
	for row := 0; row < rows; row++ {
		var line strings.Builder
		for column, group := range groups {
			cell := ""
			if row == 0 {
				cell = fmt.Sprintf("%s (%d)", group.name, len(group.tasks))
				if len(windows[column]) < len(group.tasks) {
					cell = fmt.Sprintf("%s %d-%d/%d", group.name, windowStarts[column]+1, windowStarts[column]+len(windows[column]), len(group.tasks))
				}
			} else if row-1 < len(windows[column]) {
				task := windows[column][row-1]
				mark := "  "
				if task.ID == m.selectedTaskID {
					mark = "> "
				}
				cell = mark + fmt.Sprintf("#%d %s · %s", task.ID, taskStateLabel(task), safeText(task.Title))
			}
			line.WriteString(padCell(cell, columnWidth))
			if column < len(groups)-1 {
				line.WriteString(" │ ")
			}
		}
		lines = append(lines, strings.TrimRight(line.String(), " "))
	}
	finished := []store.WorkTask{}
	if m.board != nil {
		finished = append(finished, m.board.Done...)
		finished = append(finished, m.board.History...)
	}
	if len(finished) > 0 {
		finishedVisible, finishedStart := endAlignedTaskWindow(finished, m.selectedTaskID, capacity)
		title := fmt.Sprintf("Done/Dropped (%d)", len(finished))
		if len(finishedVisible) < len(finished) {
			title += fmt.Sprintf(" · showing %d-%d", finishedStart+1, finishedStart+len(finishedVisible))
		}
		lines = append(lines, title)
		for _, task := range finishedVisible {
			lines = append(lines, taskLine(task, task.ID == m.selectedTaskID))
		}
	}
	lines = append(lines, detail...)
	return lines
}

func (m model) renderSelectedTaskDetail(width int) []string {
	task := m.selectedTask()
	if task == nil {
		return []string{"Task detail: none focused"}
	}
	lines := []string{fmt.Sprintf("Task detail #%d rev %d · %s", task.ID, task.Revision, safeText(task.Title))}
	lines = append(lines, fmt.Sprintf("Facts · group %s · lifecycle %s · activity %s · start %s · parked %t · held %t · blocked %t", task.Group, task.Lifecycle, task.Activity, task.StartPolicy, task.Parked, task.Held, task.Blocked))
	if task.ClosureAuthority != "" || task.ClosureEvidence != "" {
		lines = appendWrapped(lines, "Closure · authority "+safeText(task.ClosureAuthority)+" · evidence "+safeText(task.ClosureEvidence), width)
	}
	for _, blocker := range task.WaitsOn {
		lines = append(lines, fmt.Sprintf("Waiting on task #%d · %s · %s", blocker.TaskID, safeText(blocker.Lifecycle), safeText(blocker.Title)))
	}
	for _, hold := range task.Holds {
		lines = appendWrapped(lines, fmt.Sprintf("Hold #%d · %s", hold.ID, safeText(hold.Reason)), width)
	}
	if task.Selection != nil {
		selection := task.Selection
		lines = append(lines, fmt.Sprintf("Selection · %s · helper %s · template %s · account evidence %s", safeText(selection.State), safeText(selection.HelperState), safeText(selection.Template), remainderSummary(selection)))
	}
	for _, intent := range task.Intents {
		lines = append(lines, fmt.Sprintf("Worker intent #%d · %s · outcome %s · host %s · account %s", intent.ID, safeText(intent.State), safeText(intent.Outcome), safeText(intent.Host), safeText(intent.Account)))
	}
	for _, decision := range task.Decisions {
		lines = appendWrapped(lines, fmt.Sprintf("Task decision #%d rev %d · %s · %s", decision.ID, decision.Revision, safeText(decision.State), safeText(decision.Prompt)), width)
	}
	for _, report := range task.Reports {
		lines = appendWrapped(lines, fmt.Sprintf("Report #%d · %s · %s", report.ID, safeText(report.Kind), safeText(report.Content)), width)
	}
	if m.screen != "" && m.task != nil && m.task.ID == task.ID {
		lines = append(lines, "Worker screen:")
		lines = appendWrapped(lines, safeText(m.screen), width)
	}
	return lines
}

func remainderSummary(selection *store.Selection) string {
	if selection == nil || len(selection.Remainder) == 0 {
		return "unknown (no remainder evidence)"
	}
	var remainder []route.RemainderContext
	if err := json.Unmarshal(selection.Remainder, &remainder); err != nil || len(remainder) == 0 {
		return "unknown (unreadable remainder evidence)"
	}
	parts := make([]string, 0, len(remainder))
	for _, item := range remainder {
		state := "active"
		if item.RemainingUnknown {
			state = "unknown"
		}
		if item.Exhausted || item.CurrentZero {
			state = "exhausted"
		}
		account := item.Account
		if account == "" {
			account = "account unknown"
		}
		remaining := item.Remaining
		if remaining == "" {
			remaining = "remaining unknown"
		}
		parts = append(parts, state+" "+account+" "+remaining+" "+item.Unit)
	}
	return strings.Join(parts, "; ")
}

func (m model) renderUsage(width int) []string {
	lines := []string{"Usage · remainder/account evidence projected from authoritative task selections"}
	tasks := allBoardTasks(m.board)
	active := 0
	for _, task := range tasks {
		if task.Selection == nil || (task.Group != store.GroupWaiting && task.Group != store.GroupWorking && task.Group != store.GroupQueued && task.Group != store.GroupBacklog) {
			continue
		}
		active++
		mark := "  "
		if task.ID == m.selectedTaskID {
			mark = "> "
		}
		line := fmt.Sprintf("%sTask #%d · %s · %s", mark, task.ID, safeText(task.Title), remainderSummary(task.Selection))
		lines = appendWrapped(lines, line, width)
	}
	if active == 0 {
		lines = append(lines, "No active selected work; usage is unknown rather than zero or unlimited")
	}
	if selection := selectedUsageSelection(m); selection != nil {
		lines = append(lines, "Focused usage detail")
		lines = appendWrapped(lines, usageDetail(selection), width)
	}
	return lines
}

func selectedUsageSelection(m model) *store.Selection {
	if task := findTask(m.board, m.selectedTaskID); task != nil {
		return task.Selection
	}
	return nil
}

func usageDetail(selection *store.Selection) string {
	if selection == nil {
		return "usage unknown: no selection"
	}
	var remainder []route.RemainderContext
	if len(selection.Remainder) == 0 || json.Unmarshal(selection.Remainder, &remainder) != nil {
		return "usage unknown: no readable remainder evidence"
	}
	var b strings.Builder
	for _, item := range remainder {
		state := "active"
		if item.RemainingUnknown {
			state = "unknown"
		}
		if item.Exhausted || item.CurrentZero {
			state = "exhausted"
		}
		fmt.Fprintf(&b, "%s · account %s · outcome %s · remaining %s %s · applicability %s · source %s · file %s", state, item.Account, item.Outcome, item.Remaining, item.Unit, item.Applicability, item.Source, item.File)
		if len(item.Unknowns) > 0 {
			fmt.Fprintf(&b, " · unknowns %s", strings.Join(item.Unknowns, ","))
		}
		b.WriteString("\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func resultArtifactLocation(artifactHost string) string {
	if artifactHost == "" {
		return "unknown"
	}
	if artifactHost == "local" || artifactHost == "localhost" {
		return "host_local"
	}
	if hostname, err := os.Hostname(); err == nil && artifactHost == hostname {
		return "host_local"
	}
	return "remote_host"
}

func (m model) renderResults(width int) []string {
	lines := append([]string{"Results · Enter inspect · e export"}, m.resultsHeading()...)
	if m.resultsTruncated {
		lines = append(lines, "Result projection is explicitly truncated; narrow history with a saved view")
	}
	if len(m.results) == 0 {
		lines = append(lines, "No results")
	}
	for _, result := range m.results {
		mark := "  "
		if result.ID == m.selectedResultID {
			mark = "> "
		}
		lines = append(lines, fmt.Sprintf("%s#%d · %s · evidence %s · task %d · attempt %d · intent %d · %s", mark, result.ID, safeText(result.Kind), safeText(result.EvidenceClass), result.TaskID, result.AttemptID, result.WorkIntentID, safeText(firstLine(result.Content))))
	}
	if result := m.selectedResult(); result != nil {
		lines = append(lines, fmt.Sprintf("Result detail #%d rev %d · produced by %s · origin %s · candidate %s", result.ID, result.Revision, safeText(result.ProducedBy), safeText(result.Origin), safeText(result.CandidateSHA)))
		location := resultArtifactLocation(result.ArtifactHost)
		lines = append(lines, fmt.Sprintf("Artifact · host %s · path %s · location %s", safeText(result.ArtifactHost), safeText(result.ArtifactPath), safeText(location)))
		if result.ArtifactPath != "" && location != "host_local" {
			lines = append(lines, "Remote artifact boundary: not opened as a local path")
		}
		for _, check := range result.Checks {
			lines = append(lines, "Check "+safeText(check.Name)+" · "+safeText(check.Status)+" · command "+safeText(check.Command)+" · "+safeText(check.Summary))
		}
		for _, ref := range result.SourceRefs {
			lines = append(lines, "Source "+safeText(ref.Path)+" · line "+strconv.FormatInt(ref.Line, 10)+" · commit "+safeText(ref.Commit)+" · "+safeText(ref.URL))
		}
		lines = appendWrapped(lines, safeText(result.Content), width)
	}
	if inspection := m.resultInspection; inspection != nil {
		lines = append(lines, fmt.Sprintf("Inspection #%d · artifact location %s · size %d", inspection.Result.ID, safeText(inspection.ArtifactLocation), inspection.ArtifactSizeBytes))
		if inspection.Task != nil {
			lines = append(lines, fmt.Sprintf("Linked task #%d · %s · lifecycle %s · activity %s", inspection.Task.ID, safeText(inspection.Task.Title), safeText(inspection.Task.Lifecycle), safeText(inspection.Task.Activity)))
		}
		if inspection.Attempt != nil {
			lines = append(lines, fmt.Sprintf("Linked attempt #%d · state %s · outcome %s", inspection.Attempt.ID, safeText(inspection.Attempt.State), safeText(inspection.Attempt.Outcome)))
		}
		if inspection.WorkIntent != nil {
			lines = append(lines, fmt.Sprintf("Linked worker intent #%d · state %s · outcome %s · host %s · workspace %s", inspection.WorkIntent.ID, safeText(inspection.WorkIntent.State), safeText(inspection.WorkIntent.Outcome), safeText(inspection.WorkIntent.Host), safeText(inspection.WorkIntent.Workspace)))
		}
		if inspection.ArtifactLocation == "remote_host" {
			lines = append(lines, "Remote artifact boundary: not opened as a local path")
		}
		if inspection.ArtifactPreviewError != "" {
			lines = append(lines, "Artifact preview error: "+safeText(inspection.ArtifactPreviewError))
		}
		if inspection.ArtifactPreview != "" {
			lines = append(lines, "Artifact preview:")
			lines = appendWrapped(lines, safeText(inspection.ArtifactPreview), width)
		}
	}
	if export := m.resultExport; export != nil {
		lines = append(lines, fmt.Sprintf("Export #%d · format %s · artifact location %s", export.Result.ID, safeText(export.Format), safeText(export.ArtifactLocation)))
		lines = appendWrapped(lines, safeText(export.Text), width)
	}
	return lines
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}

func (m model) renderMemory(width int) []string {
	lines := []string{"Memory · Enter inspect · e edit externally with expected revision"}
	memorySources := m.effectiveMemorySources()
	if len(memorySources) == 0 {
		lines = append(lines, "No memory sources effective for the active project")
	}
	for _, memory := range memorySources {
		mark := "  "
		if memoryKey(memory) == m.selectedMemoryKey {
			mark = "> "
		}
		lines = append(lines, fmt.Sprintf("%s%s · scope %s · rev %d · hash %s · %s", mark, safeText(memory.Name), safeText(memory.Scope), memory.Revision, safeText(memory.ContentHash), safeText(memory.Location)))
	}
	if memory := selectedMemory(m); memory != nil {
		lines = append(lines, fmt.Sprintf("Memory detail %s · scope %s · project %s · rev %d", safeText(memory.Name), safeText(memory.Scope), safeText(memory.ProjectRoot), memory.Revision))
		lines = append(lines, fmt.Sprintf("Provenance · updated by %s · origin %s · request %s", safeText(memory.UpdatedBy), safeText(memory.Origin), safeText(memory.LastRequestID)))
		lines = appendWrapped(lines, safeText(memory.Content), width)
	}
	if m.memoryItem != nil {
		lines = append(lines, fmt.Sprintf("Inspected memory %s · rev %d · hash %s", safeText(m.memoryItem.Name), m.memoryItem.Revision, safeText(m.memoryItem.ContentHash)))
	}
	if len(m.servedSources) > 0 {
		lines = append(lines, "Served source revisions")
		for _, served := range m.servedSources {
			lines = append(lines, fmt.Sprintf("%s · %s · rev %d · hash %s · delivery %s · delivered_at %d · handoff %s", safeText(served.SourceType), safeText(served.Name), served.Revision, safeText(served.ContentHash), safeText(served.DeliveryState), served.DeliveredAt, safeText(served.HandoffRef)))
		}
	}
	return lines
}

func (m model) renderSkills(width int) []string {
	lines := []string{"Skills · Enter read · e edit externally with expected revision and content version"}
	skillSources := m.effectiveSkillSources()
	if len(skillSources) == 0 {
		lines = append(lines, "No skill sources effective for the active project")
	}
	for _, skill := range skillSources {
		mark := "  "
		if skill.Name == m.selectedSkillName {
			mark = "> "
		}
		lines = append(lines, fmt.Sprintf("%s%s · scope %s · rev %d · hash %s (%s) · %s", mark, safeText(skill.Name), safeText(skill.Scope), skill.Revision, safeText(skill.ContentHash), safeText(skill.ContentHashStatus), safeText(skill.Location)))
	}
	if skill := selectedSkill(m); skill != nil {
		lines = append(lines, fmt.Sprintf("Skill detail %s · root %s · path %s", safeText(skill.Name), safeText(skill.Root), safeText(skill.RelativePath)))
		lines = append(lines, fmt.Sprintf("Provenance · updated by %s · origin %s · request %s", safeText(skill.UpdatedBy), safeText(skill.Origin), safeText(skill.LastRequestID)))
	}
	if m.skill != nil {
		lines = append(lines, fmt.Sprintf("Read skill %s · version %s · source rev %d", safeText(m.skill.Source.Name), safeText(m.skill.Version), m.skill.Source.Revision))
		lines = appendWrapped(lines, safeText(m.skill.Content), width)
	}
	return lines
}

func (m model) renderViews(width int) []string {
	lines := []string{"Views · h/l select view · Enter evaluate · j/k row · [/] action · v invoke selected action"}
	if len(m.views) == 0 {
		lines = append(lines, "No saved views")
	}
	for _, view := range m.views {
		mark := "  "
		if view.Name == m.selectedViewName {
			mark = "> "
		}
		actions := strings.Join(view.Spec.Actions, ",")
		if actions == "" {
			actions = "no actions"
		}
		lines = append(lines, fmt.Sprintf("%s%s · rev %d · %s · actions %s", mark, safeText(view.Name), view.Revision, safeText(view.Title), safeText(actions)))
	}
	if view := m.selectedView(); view != nil {
		lines = appendWrapped(lines, "View detail "+safeText(view.Name)+" · "+safeText(view.Description), width)
		if action := m.selectedViewAction(); action != "" {
			lines = append(lines, "Selected action "+safeText(action))
		}
		for _, section := range view.Spec.Sections {
			lines = append(lines, "Section "+safeText(section.Source)+" · "+safeText(section.Title))
		}
	}
	if evaluation := m.viewEvaluation; evaluation != nil {
		lines = append(lines, "Evaluation "+safeText(evaluation.View.Name)+" rev "+strconv.FormatInt(evaluation.View.Revision, 10))
		for sectionIndex, section := range evaluation.Sections {
			lines = append(lines, "Section "+safeText(section.Title)+" · source "+safeText(section.Source))
			if len(section.Rows) == 0 {
				lines = append(lines, "  no rows")
			}
			for rowIndex, row := range section.Rows {
				cells := make([]string, 0, len(section.Columns))
				for _, column := range section.Columns {
					cells = append(cells, column+"="+safeText(formatViewCell(row[column])))
				}
				mark := "  "
				if evaluatedViewRowKey(sectionIndex, rowIndex, section.Source, row) == m.selectedViewRowKey {
					mark = "> "
				}
				lines = append(lines, mark+strings.Join(cells, " · "))
			}
		}
	}
	return lines
}

// staleRows marks connection rows the latest snapshot or list failed to
// replace.
const staleRows = "Connections as last read · the latest read failed"

func (m model) renderConnections(width int) []string {
	lines := []string{"Connections · Enter inspect · p/u pause/resume · y/n answer focused question · t targeted reply"}
	if m.reads.rowsFailed {
		lines = append(lines, staleRows)
	}
	if len(m.connections) == 0 {
		lines = append(lines, "No connections")
	}
	selected := m.selectedConnection()
	for _, connection := range m.connections {
		mark := "  "
		if connection.ConnectionID == selected.ConnectionID {
			mark = "> "
		}
		// Health comes right after the ID, so it fits 80 columns.
		lines = append(lines, fmt.Sprintf("%s%s · health %s · status %s · %s · account %s · epoch %s", mark, safeText(connection.ConnectionID), safeText(connection.HealthState), safeText(connection.Status), safeText(connection.Provider), safeText(connection.AccountLabel), safeText(connection.AccountEpoch)))
	}
	if connection := m.selectedConnection(); connection != nil {
		lines = append(lines, fmt.Sprintf("Connection detail %s · workspace %s · actions %s · events %s", safeText(connection.ConnectionID), safeText(connection.WorkspaceLabel), safeText(strings.Join(connection.SupportedActions, ",")), safeText(strings.Join(connection.EventCapabilities, ","))))
		credentialState := m.credentialStates[connection.ConnectionID]
		switch {
		case credentialState != "":
		case m.reads.inspecting(connection.ConnectionID):
			credentialState = "unknown (reading)"
		default:
			credentialState = "unknown (inspect connection)"
		}
		lines = append(lines, "Credential custody state "+safeText(credentialState))
		if connection.HealthReason != "" {
			lines = append(lines, "Health reason "+safeText(connection.HealthReason))
		}
		if m.reads.grantsFailed && connection.ConnectionID == m.reads.grantTarget {
			lines = append(lines, "Grants unknown · the latest grant read failed · Enter reads them again")
		}
		for _, grant := range m.shownGrants(*connection) {
			// The state comes first, so it fits 80 columns.
			state := "live"
			if grant.RevokedAt != 0 {
				state = "revoked"
			}
			lines = append(lines, fmt.Sprintf("Grant %s · %s · %s · kind %s", state, safeText(grant.GrantID), safeText(grant.ActionID), safeText(grant.GrantKind)))
		}
	}
	if m.pendingAuthorization.url != "" {
		lines = append(lines, "Authorization in progress · attempt "+safeText(m.pendingAuthorization.attemptID))
		lines = appendWrapped(lines, "Open in browser: "+safeText(m.pendingAuthorization.url), width)
		lines = append(lines, "Complete with /connection-oauth-complete CONNECTION "+safeText(m.pendingAuthorization.attemptID)+" REDIRECT_URL")
	}
	if len(m.questions) == 0 {
		lines = append(lines, "No provider questions")
	}
	for _, question := range m.questions {
		mark := "  "
		if question.QuestionID == m.selectedQuestionID {
			mark = "* "
		}
		lines = appendWrapped(lines, fmt.Sprintf("%sQuestion %s · %s · state %s · request %s v%d · choices %s · expires %s", mark, safeText(question.QuestionID), safeText(question.ProviderAction), safeText(question.State), safeText(question.ProviderRequestID), question.ProviderRequestVersion, safeText(strings.Join(question.Choices, ",")), questionExpiryText(question.ExpiresAt)), width)
		lines = appendWrapped(lines, fmt.Sprintf("Provider request %s · version %d · expires %s", safeText(question.ProviderRequestID), question.ProviderRequestVersion, questionExpiryText(question.ExpiresAt)), width)
		if question.OriginatingRunID != 0 {
			lines = append(lines, fmt.Sprintf("Originating task %d · run %d · step %d", question.OriginatingTaskID, question.OriginatingRunID, question.OriginatingStepID))
		}
		lines = appendWrapped(lines, "Target "+safeText(question.Target.String()), width)
		if len(question.PriorCompletedStepReceipts) != 0 {
			lines = appendWrapped(lines, "Prior completed steps "+safeText(question.PriorCompletedStepReceipts.String()), width)
		}
		if question.ContinuationRef != "" {
			lines = append(lines, "Continuation "+safeText(question.ContinuationRef))
		}
		lines = appendWrapped(lines, "Answer command "+safeText(providerQuestionAnswerCommand(question)), width)
	}
	return lines
}

func (m model) renderRoutines(width int) []string {
	lines := []string{"Routines · Enter inspect · r run · p/u pause/resume"}
	if len(m.routines) == 0 {
		lines = append(lines, "No routines")
	}
	for _, routine := range m.routines {
		mark := "  "
		if routine.Routine.RoutineID == m.selectedRoutineID {
			mark = "> "
		}
		lines = append(lines, fmt.Sprintf("%s%s · %s · state %s · rev %d · next %s", mark, safeText(routine.Routine.RoutineID), safeText(routine.Routine.Name), safeText(routine.Routine.State), routine.Routine.CurrentRevision, routineClockText(routine.Routine.NextFireAt)))
		if cursor := routine.EventCursor; cursor != nil {
			lines = append(lines, fmt.Sprintf("  event cursor generation %d · continuity gap %t · recovery %s · retry %s", cursor.CursorGeneration, cursor.ContinuityGap, safeText(cursor.RecoveryClass), routineClockText(cursor.RetryAfterAt)))
		}
	}
	if routine := m.selectedRoutine(); routine != nil {
		var b strings.Builder
		renderRoutineDetail(&b, *routine)
		for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
			lines = appendWrapped(lines, line, width)
		}
	}
	if len(m.routinePreview) > 0 {
		var b strings.Builder
		renderRoutinePreview(&b, m.routinePreview)
		lines = append(lines, strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")...)
	}
	if m.routineRun != nil {
		var b strings.Builder
		renderRoutineRunDetail(&b, *m.routineRun)
		for _, line := range strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n") {
			lines = appendWrapped(lines, line, width)
		}
	}
	return lines
}
