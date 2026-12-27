package tui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func surfaceIndex(surface string) int {
	for index, name := range surfaceOrder() {
		if name == surface {
			return index
		}
	}
	return 0
}

func (m model) cycleSurface(delta int) (model, tea.Cmd) {
	ordered := surfaceOrder()
	index := (surfaceIndex(m.surface) + delta + len(ordered)) % len(ordered)
	return m.gotoSurface(ordered[index])
}

func (m model) gotoSurface(surface string) (model, tea.Cmd) {
	m.surface = surface
	m.scroll = 0
	m.bodyFocus = true
	m.input.Blur()
	if surface == "Results" {
		// Opening Results chooses the newest results (see results.go).
		m = m.chooseResults("")
	}
	return m.surfaceRead()
}

// surfaceRead reads what the open surface shows: on Results, the newest
// results while they are chosen; a saved view chosen is read again after
// the snapshot a refresh takes (readView).
func (m model) surfaceRead() (model, tea.Cmd) {
	req := func(command string) tea.Cmd {
		return m.request(protocol.Request{Command: command, Space: m.space}, false)
	}
	switch m.surface {
	case "Tasks", "Usage":
		return m, req("board")
	case "Routines":
		return m, req("routine-list")
	case "Connections":
		// Reading Connections, on opening it or on a refresh there, never
		// removes the dropped-reads row (rule 8): neither its list, which
		// can wait for the slot, nor the provider questions sent with it.
		m, list := m.wantRead(readList, "")
		questions := req("list-provider-questions")
		return m, tea.Batch(list, func() tea.Msg {
			msg := questions().(response)
			msg.operator = false
			return msg
		})
	case "Results":
		if m.choice.name != "" {
			return m, nil
		}
		return m, req("list-results")
	case "Memory":
		return m, m.request(protocol.Request{Command: "list-memory-sources", Space: m.space, ProjectRoot: m.activeProject}, false)
	case "Skills":
		return m, m.request(protocol.Request{Command: "list-skill-sources", Space: m.space, ProjectRoot: m.activeProject}, false)
	case "Views":
		return m, req("list-views")
	default:
		return m.snapshot()
	}
}

// refresh takes a snapshot and reads the open surface.
func (m model) refresh() (model, tea.Cmd) {
	m, snapshot := m.snapshot()
	m, surface := m.surfaceRead()
	return m, tea.Batch(snapshot, surface)
}

func memoryKey(memory store.Memory) string {
	scope := memory.Scope
	if scope == "" {
		scope = "space"
	}
	return scope + "\x00" + memory.Name + "\x00" + memory.ProjectRoot
}

func allBoardTasks(board *store.Board) []store.WorkTask {
	if board == nil {
		return nil
	}
	tasks := make([]store.WorkTask, 0)
	tasks = append(tasks, board.Waiting...)
	tasks = append(tasks, board.Backlog...)
	tasks = append(tasks, board.Queued...)
	tasks = append(tasks, board.Working...)
	tasks = append(tasks, board.Done...)
	tasks = append(tasks, board.History...)
	return tasks
}

func narrowGroupTasks(board *store.Board, group string) []store.WorkTask {
	if board == nil {
		return nil
	}
	switch group {
	case store.GroupWorking:
		return board.Working
	case store.GroupQueued:
		return board.Queued
	case store.GroupBacklog:
		return board.Backlog
	case store.GroupDone:
		return append(append([]store.WorkTask{}, board.Done...), board.History...)
	default:
		return board.Waiting
	}
}

func (m model) visibleTasks() []store.WorkTask {
	if m.width >= 120 {
		return allBoardTasks(m.board)
	}
	return narrowGroupTasks(m.board, m.taskGroup)
}

func findTask(board *store.Board, id int64) *store.WorkTask {
	if id == 0 {
		return nil
	}
	for _, task := range allBoardTasks(board) {
		if task.ID == id {
			copy := task
			return &copy
		}
	}
	return nil
}

func (m model) selectedTask() *store.WorkTask {
	return findTask(m.board, m.selectedTaskID)
}

func (m model) effectiveMemorySources() []store.Memory {
	if m.activeProject == "" {
		return append([]store.Memory{}, m.memory...)
	}
	result := make([]store.Memory, 0, len(m.memory))
	for _, memory := range m.memory {
		if memory.Scope == "" || memory.Scope == "space" || memory.ProjectRoot == m.activeProject {
			result = append(result, memory)
		}
	}
	return result
}

func (m model) effectiveSkillSources() []store.SkillSource {
	if m.activeProject == "" {
		return append([]store.SkillSource{}, m.skills...)
	}
	result := make([]store.SkillSource, 0, len(m.skills))
	for _, skill := range m.skills {
		if skill.Scope == "space" || skill.Root == m.activeProject {
			result = append(result, skill)
		}
	}
	return result
}

func selectedMemory(m model) *store.Memory {
	memory := m.effectiveMemorySources()
	for index := range memory {
		if memoryKey(memory[index]) == m.selectedMemoryKey {
			return &memory[index]
		}
	}
	if len(memory) == 0 {
		return nil
	}
	return &memory[0]
}

func selectedSkill(m model) *store.SkillSource {
	skills := m.effectiveSkillSources()
	for index := range skills {
		if skills[index].Name == m.selectedSkillName {
			return &skills[index]
		}
	}
	if len(skills) == 0 {
		return nil
	}
	return &skills[0]
}

func (m model) selectedResult() *store.Result {
	for index := range m.results {
		if m.results[index].ID == m.selectedResultID {
			return &m.results[index]
		}
	}
	if len(m.results) == 0 {
		return nil
	}
	return &m.results[0]
}

func (m model) selectedView() *store.View {
	for index := range m.views {
		if m.views[index].Name == m.selectedViewName {
			return &m.views[index]
		}
	}
	if len(m.views) == 0 {
		return nil
	}
	return &m.views[0]
}

func (m model) selectedConnection() *store.Connection {
	for index := range m.connections {
		if m.connections[index].ConnectionID == m.selectedConnectionID {
			return &m.connections[index]
		}
	}
	if len(m.connections) == 0 {
		return nil
	}
	return &m.connections[0]
}

func (m model) selectedQuestion() *store.ProviderQuestion {
	for index := range m.questions {
		if m.questions[index].QuestionID == m.selectedQuestionID {
			return &m.questions[index]
		}
	}
	for index := range m.questions {
		if m.questions[index].State == "pending" {
			return &m.questions[index]
		}
	}
	if len(m.questions) == 0 {
		return nil
	}
	return &m.questions[0]
}

func (m model) selectedRoutine() *store.RoutineView {
	for index := range m.routines {
		if m.routines[index].Routine.RoutineID == m.selectedRoutineID {
			return &m.routines[index]
		}
	}
	if len(m.routines) == 0 {
		return nil
	}
	return &m.routines[0]
}

func (m model) reconcileSelections() model {
	if len(m.projects) > 0 {
		found := false
		for _, project := range m.projects {
			if project.Root == m.activeProject {
				found = true
				break
			}
		}
		if !found {
			m.activeProject = m.projects[0].Root
		}
	} else {
		m.activeProject = ""
	}
	if task := findTask(m.board, m.selectedTaskID); task != nil {
		if m.width < 120 && task.Group != m.taskGroup {
			if task.Group == store.GroupHistory {
				m.taskGroup = store.GroupDone
			} else {
				m.taskGroup = task.Group
			}
		}
	} else {
		tasks := m.visibleTasks()
		if len(tasks) == 0 {
			tasks = allBoardTasks(m.board)
		}
		if len(tasks) > 0 {
			m.selectedTaskID = tasks[0].ID
			if m.width < 120 {
				if tasks[0].Group == store.GroupHistory {
					m.taskGroup = store.GroupDone
				} else {
					m.taskGroup = tasks[0].Group
				}
			}
		} else {
			m.selectedTaskID = 0
		}
	}
	if len(m.decisions) > 0 {
		found := false
		for _, decision := range m.decisions {
			if decision.ID == m.selectedDecisionID {
				found = true
				break
			}
		}
		if !found {
			m.selectedDecisionID = m.decisions[0].ID
		}
	} else {
		m.selectedDecisionID = 0
	}
	if len(m.questions) > 0 {
		found := false
		for _, question := range m.questions {
			if question.QuestionID == m.selectedQuestionID {
				found = true
				break
			}
		}
		if !found {
			selected := m.questions[0]
			for _, question := range m.questions {
				if question.State == "pending" {
					selected = question
					break
				}
			}
			m.selectedQuestionID = selected.QuestionID
		}
	} else {
		m.selectedQuestionID = ""
	}
	if len(m.results) > 0 {
		found := false
		for _, result := range m.results {
			if result.ID == m.selectedResultID {
				found = true
				break
			}
		}
		if !found {
			m.selectedResultID = m.results[0].ID
		}
	} else {
		m.selectedResultID = 0
	}
	if len(m.routines) > 0 {
		found := false
		for _, routine := range m.routines {
			if routine.Routine.RoutineID == m.selectedRoutineID {
				found = true
				break
			}
		}
		if !found {
			m.selectedRoutineID = m.routines[0].Routine.RoutineID
		}
	} else {
		m.selectedRoutineID = ""
	}
	if len(m.views) > 0 {
		found := false
		for _, view := range m.views {
			if view.Name == m.selectedViewName {
				found = true
				break
			}
		}
		if !found {
			m.selectedViewName = m.views[0].Name
			m.selectedViewActionIndex = 0
			m.selectedViewRowKey = ""
		}
	} else {
		m.selectedViewName = ""
		m.selectedViewActionIndex = 0
		m.selectedViewRowKey = ""
	}
	if view := m.selectedView(); view != nil && len(view.Spec.Actions) > 0 {
		if m.selectedViewActionIndex < 0 || m.selectedViewActionIndex >= len(view.Spec.Actions) {
			m.selectedViewActionIndex = 0
		}
	} else {
		m.selectedViewActionIndex = 0
	}
	rows := m.evaluatedViewRows()
	if len(rows) == 0 {
		m.selectedViewRowKey = ""
	} else {
		found := false
		for _, row := range rows {
			if row.key == m.selectedViewRowKey {
				found = true
				break
			}
		}
		if !found {
			m.selectedViewRowKey = rows[0].key
		}
	}
	memorySources := m.effectiveMemorySources()
	if len(memorySources) > 0 {
		found := false
		for _, memory := range memorySources {
			if memoryKey(memory) == m.selectedMemoryKey {
				found = true
				break
			}
		}
		if !found {
			m.selectedMemoryKey = memoryKey(memorySources[0])
		}
	} else {
		m.selectedMemoryKey = ""
	}
	skillSources := m.effectiveSkillSources()
	if len(skillSources) > 0 {
		found := false
		for _, skill := range skillSources {
			if skill.Name == m.selectedSkillName {
				found = true
				break
			}
		}
		if !found {
			m.selectedSkillName = skillSources[0].Name
		}
	} else {
		m.selectedSkillName = ""
	}
	if len(m.connections) > 0 {
		found := false
		for _, connection := range m.connections {
			if connection.ConnectionID == m.selectedConnectionID {
				found = true
				break
			}
		}
		if !found {
			m.selectedConnectionID = m.connections[0].ConnectionID
		}
	} else {
		m.selectedConnectionID = ""
	}
	return m
}

func moveIndex(current, delta, length int) int {
	if length == 0 {
		return 0
	}
	next := current + delta
	if next < 0 {
		return 0
	}
	if next >= length {
		return length - 1
	}
	return next
}

func moveStringID(ids []string, current string, delta int) string {
	if len(ids) == 0 {
		return ""
	}
	index := 0
	for i, id := range ids {
		if id == current {
			index = i
			break
		}
	}
	return ids[moveIndex(index, delta, len(ids))]
}

func moveIntID(ids []int64, current int64, delta int) int64 {
	if len(ids) == 0 {
		return 0
	}
	index := 0
	for i, id := range ids {
		if id == current {
			index = i
			break
		}
	}
	return ids[moveIndex(index, delta, len(ids))]
}

func (m model) moveSelection(delta int) model {
	switch m.surface {
	case "Tasks":
		tasks := m.visibleTasks()
		ids := make([]int64, 0, len(tasks))
		for _, task := range tasks {
			ids = append(ids, task.ID)
		}
		m.selectedTaskID = moveIntID(ids, m.selectedTaskID, delta)
	case "Usage":
		tasks := allBoardTasks(m.board)
		ids := make([]int64, 0, len(tasks))
		for _, task := range tasks {
			ids = append(ids, task.ID)
		}
		m.selectedTaskID = moveIntID(ids, m.selectedTaskID, delta)
	case "Results":
		ids := make([]int64, 0, len(m.results))
		for _, result := range m.results {
			ids = append(ids, result.ID)
		}
		m.selectedResultID = moveIntID(ids, m.selectedResultID, delta)
	case "Memory":
		memorySources := m.effectiveMemorySources()
		ids := make([]string, 0, len(memorySources))
		for _, memory := range memorySources {
			ids = append(ids, memoryKey(memory))
		}
		m.selectedMemoryKey = moveStringID(ids, m.selectedMemoryKey, delta)
	case "Skills":
		skillSources := m.effectiveSkillSources()
		ids := make([]string, 0, len(skillSources))
		for _, skill := range skillSources {
			ids = append(ids, skill.Name)
		}
		m.selectedSkillName = moveStringID(ids, m.selectedSkillName, delta)
	case "Views":
		m = m.moveViewSelection(delta)
	case "Connections":
		ids := make([]string, 0, len(m.connections))
		for _, connection := range m.connections {
			ids = append(ids, connection.ConnectionID)
		}
		m.selectedConnectionID = moveStringID(ids, m.selectedConnectionID, delta)
	case "Routines":
		ids := make([]string, 0, len(m.routines))
		for _, routine := range m.routines {
			ids = append(ids, routine.Routine.RoutineID)
		}
		m.selectedRoutineID = moveStringID(ids, m.selectedRoutineID, delta)
	case "Thread":
		ids := make([]int64, 0, len(m.decisions))
		for _, decision := range m.decisions {
			ids = append(ids, decision.ID)
		}
		m.selectedDecisionID = moveIntID(ids, m.selectedDecisionID, delta)
	}
	return m
}

func (m model) moveQuestionSelection(delta int) model {
	ids := make([]string, 0, len(m.questions))
	for _, question := range m.questions {
		ids = append(ids, question.QuestionID)
	}
	m.selectedQuestionID = moveStringID(ids, m.selectedQuestionID, delta)
	return m
}

func (m model) mutationReady() bool {
	if m.busy || m.pending != nil {
		m.notice = "A host request is still unacknowledged; Ctrl+R retries it"
		return false
	}
	return true
}

func (m model) beginMutation(req protocol.Request) (model, tea.Cmd) {
	if !m.mutationReady() {
		return m, nil
	}
	return m.submitRequest(req, false)
}

func (m model) mutateSelectedTask(command string) (model, tea.Cmd) {
	task := m.selectedTask()
	if task == nil {
		m.notice = "No task is focused"
		return m, nil
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	if revisionGuardedTaskCommand(command) && task.Revision <= 0 {
		m.notice = fmt.Sprintf("Task #%d is missing the displayed positive task revision", task.ID)
		return m, nil
	}
	req := protocol.Request{Command: command, Space: m.space, RequestID: requestID, TaskID: task.ID, ExpectedRevision: task.Revision}
	return m.beginMutation(req)
}

func taskAttachable(task *store.WorkTask) bool {
	if task == nil {
		return false
	}
	if task.Writer != nil && task.Writer.Claimed && task.Writer.Address != "" {
		return true
	}
	for _, intent := range task.Intents {
		if intent.State == "started" && intent.Address != "" {
			return true
		}
	}
	return false
}

func (m model) attachSelectedTask() (model, tea.Cmd) {
	task := m.selectedTask()
	if task == nil {
		m.notice = "No task is focused"
		return m, nil
	}
	if !taskAttachable(task) {
		m.notice = fmt.Sprintf("Task #%d has no started worker to attach", task.ID)
		return m, nil
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	return m.beginMutation(protocol.Request{Command: "attach-worker", Space: m.space, RequestID: requestID, TaskID: task.ID})
}

func (m model) inspectSelectedTask() (model, tea.Cmd) {
	task := m.selectedTask()
	if task == nil {
		m.notice = "No task is focused"
		return m, nil
	}
	return m, m.request(protocol.Request{Command: "inspect-task", Space: m.space, TaskID: task.ID}, false)
}

func (m model) prepareCloseTask() (model, tea.Cmd) {
	task := m.selectedTask()
	if task == nil {
		m.notice = "No task is focused"
		return m, nil
	}
	if m.input.Value() != "" {
		m.notice = "The composer holds a draft; send or clear it before preparing /task-close"
		return m, nil
	}
	command := fmt.Sprintf("/task-close %d local-user ", task.ID)
	m.input.SetValue(command)
	m.bodyFocus = false
	m.input.Focus()
	m.notice = "Add close evidence, then Enter; the host enforces all close guards"
	return m, nil
}

func (m model) replyToSelectedTask() (model, tea.Cmd) {
	task := m.selectedTask()
	if task == nil {
		m.notice = "No task is focused"
		return m, nil
	}
	m.replyTarget = replyTarget{kind: replyTask, taskID: task.ID}
	m.bodyFocus = false
	m.input.Focus()
	return m, nil
}

func (m model) pendingTaskDecision(task *store.WorkTask) *store.WorkDecision {
	if task == nil {
		return nil
	}
	for index := range task.Decisions {
		if task.Decisions[index].State == "pending" {
			return &task.Decisions[index]
		}
	}
	return nil
}

func (m model) replyToSelectedTaskDecision() (model, tea.Cmd) {
	task := m.selectedTask()
	decision := m.pendingTaskDecision(task)
	if decision == nil {
		m.notice = "Focused task has no pending decision"
		return m, nil
	}
	m.replyTarget = replyTarget{kind: replyTaskDecision, taskID: task.ID, decisionID: decision.ID, revision: decision.Revision}
	m.bodyFocus = false
	m.input.Focus()
	return m, nil
}

func (m model) inspectSelectedResult() (model, tea.Cmd) {
	result := m.selectedResult()
	if result == nil {
		m.notice = "No result is focused"
		return m, nil
	}
	return m, m.request(protocol.Request{Command: "inspect-result", Space: m.space, ResultID: result.ID}, false)
}

func (m model) exportSelectedResult() (model, tea.Cmd) {
	result := m.selectedResult()
	if result == nil {
		m.notice = "No result is focused"
		return m, nil
	}
	return m, m.request(protocol.Request{Command: "export-result", Space: m.space, ResultID: result.ID}, false)
}

func (m model) inspectSelectedMemory() (model, tea.Cmd) {
	memory := selectedMemory(m)
	if memory == nil {
		m.notice = "No memory is focused"
		return m, nil
	}
	scope := memory.Scope
	if scope == "" {
		scope = "space"
	}
	return m, m.request(protocol.Request{Command: "inspect-memory", Space: m.space, Name: memory.Name, Scope: scope, ProjectRoot: memory.ProjectRoot}, false)
}

func (m model) editSelectedMemory() (model, tea.Cmd) {
	if !m.mutationReady() {
		return m, nil
	}
	memory := selectedMemory(m)
	if memory == nil {
		m.notice = "No memory is focused"
		return m, nil
	}
	scope := memory.Scope
	if scope == "" {
		scope = "space"
	}
	return m.openEditorWithNotice(editorTarget{kind: editorTargetMemory, name: memory.Name, scope: scope, projectRoot: memory.ProjectRoot, expectedRevision: memory.Revision, original: memory.Content})
}

func (m model) readSelectedSkill() (model, tea.Cmd) {
	skill := selectedSkill(m)
	if skill == nil {
		m.notice = "No skill is focused"
		return m, nil
	}
	m.skillEditRequested = false
	return m, m.request(protocol.Request{Command: "read-skill", Space: m.space, Name: skill.Name}, false)
}

func (m model) editSelectedSkill() (model, tea.Cmd) {
	if !m.mutationReady() {
		return m, nil
	}
	skill := selectedSkill(m)
	if skill == nil {
		m.notice = "No skill is focused"
		return m, nil
	}
	if m.skill != nil && m.skill.Source.Name == skill.Name && m.skill.Source.Root == skill.Root && m.skill.Source.Revision == skill.Revision && m.skill.Version != "" {
		return m.openEditorWithNotice(editorTarget{kind: editorTargetSkill, name: skill.Name, root: skill.Root, expectedRevision: skill.Revision, expectedVersion: m.skill.Version, original: m.skill.Content})
	}
	m.skillEditRequested = true
	m.notice = "Loading skill before editing"
	return m, m.request(protocol.Request{Command: "read-skill", Space: m.space, Name: skill.Name}, false)
}

func (m model) evaluateSelectedView() (model, tea.Cmd) {
	view := m.selectedView()
	if view == nil {
		m.notice = "No view is focused"
		return m, nil
	}
	return m, m.request(protocol.Request{Command: "evaluate-view", Space: m.space, Name: view.Name}, false)
}

func (m model) inspectSelectedConnection() (model, tea.Cmd) {
	connection := m.selectedConnection()
	if connection == nil {
		m.notice = "No connection is focused"
		return m, nil
	}
	id := connection.ConnectionID
	m, inspect := m.wantRead(readInspection, id)
	m, grants := m.wantRead(readGrants, id)
	return m, tea.Batch(inspect, grants)
}

func (m model) pauseResumeSelectedConnection(pause bool) (model, tea.Cmd) {
	connection := m.selectedConnection()
	if connection == nil {
		m.notice = "No connection is focused"
		return m, nil
	}
	command := "resume-connection"
	if pause {
		command = "pause-connection"
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	return m.beginMutation(protocol.Request{Command: command, Space: m.space, RequestID: requestID, ConnectionID: connection.ConnectionID})
}

func providerQuestionChoice(question store.ProviderQuestion, operation string) (string, bool) {
	for _, choice := range question.Choices {
		if choice == operation {
			return choice, true
		}
	}
	if len(question.Choices) == 1 {
		if operation == "decline" {
			if question.Choices[0] == "allow" {
				return "decline", true
			}
			return "", false
		}
		return question.Choices[0], true
	}
	return "", false
}

func (m model) settleSelectedQuestion(operation string) (model, tea.Cmd) {
	question := m.selectedQuestion()
	if question == nil {
		m.notice = "No provider question is focused"
		return m, nil
	}
	if question.State != "pending" {
		m.notice = "Provider question is already settled or expired"
		return m, nil
	}
	choice, ok := providerQuestionChoice(*question, operation)
	if !ok {
		if operation == "decline" {
			m.notice = "Provider question has no unambiguous decline choice; use t and type one explicitly"
		} else {
			m.notice = "Provider question has multiple exact choices; use t and type one explicitly"
		}
		return m, nil
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	return m.beginMutation(protocol.Request{Command: "settle-provider-question", Space: m.space, RequestID: requestID, QuestionID: question.QuestionID, ProviderRequestID: question.ProviderRequestID, ProviderRequestVersion: question.ProviderRequestVersion, QuestionOperation: operation, Choice: choice, SettledBy: "tui"})
}

func (m model) replyToSelectedQuestion() (model, tea.Cmd) {
	question := m.selectedQuestion()
	if question == nil {
		m.notice = "No provider question is focused"
		return m, nil
	}
	choice := ""
	if len(question.Choices) > 0 {
		choice = question.Choices[0]
	}
	m.replyTarget = replyTarget{kind: replyProviderQuestion, questionID: question.QuestionID, providerRequestID: question.ProviderRequestID, providerRequestVersion: question.ProviderRequestVersion, choice: choice}
	m.bodyFocus = false
	m.input.Focus()
	return m, nil
}

func (m model) inspectSelectedRoutine() (model, tea.Cmd) {
	routine := m.selectedRoutine()
	if routine == nil {
		m.notice = "No routine is focused"
		return m, nil
	}
	return m, m.request(protocol.Request{Command: "routine-inspect", Space: m.space, RoutineID: routine.Routine.RoutineID}, false)
}

func (m model) runSelectedRoutine() (model, tea.Cmd) {
	routine := m.selectedRoutine()
	if routine == nil {
		m.notice = "No routine is focused"
		return m, nil
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	return m.beginMutation(protocol.Request{Command: "routine-run", Space: m.space, RequestID: requestID, RoutineID: routine.Routine.RoutineID})
}

func (m model) pauseResumeSelectedRoutine(pause bool) (model, tea.Cmd) {
	routine := m.selectedRoutine()
	if routine == nil {
		m.notice = "No routine is focused"
		return m, nil
	}
	command := "routine-resume"
	if pause {
		command = "routine-pause"
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	return m.beginMutation(protocol.Request{Command: command, Space: m.space, RequestID: requestID, RoutineID: routine.Routine.RoutineID, TargetRevision: routine.Routine.CurrentRevision})
}

func (m model) openComposerEditor() (model, tea.Cmd) {
	return m.openEditorWithNotice(editorTarget{kind: editorTargetComposer, original: m.input.Value()})
}

func (m model) openEditorWithNotice(target editorTarget) (model, tea.Cmd) {
	cmd, err := openEditor(target)
	if err != nil {
		m.notice = "Editor handoff unavailable; draft preserved: " + err.Error()
		return m, nil
	}
	m.notice = "Editing externally; host polling continues"
	return m, cmd
}

func (m model) replyToSelectedMemoryDecision() (model, tea.Cmd) {
	decision := m.currentMemoryDecision()
	if decision == nil {
		m.notice = "No memory decision is focused"
		return m, nil
	}
	m.replyTarget = replyTarget{kind: replyMemoryDecision, decisionID: decision.ID, revision: decision.Revision, targetRevision: decision.TargetRevision}
	m.bodyFocus = false
	m.input.Focus()
	return m, nil
}

func (m model) handleSurfaceKey(msg tea.KeyPressMsg) (bool, model, tea.Cmd) {
	key := msg.String()
	if key == "j" || key == "down" {
		if m.surface == "Views" && len(m.evaluatedViewRows()) != 0 {
			return true, m.moveViewRowSelection(1), nil
		}
		return true, m.moveSelection(1), nil
	}
	if key == "k" || key == "up" {
		if m.surface == "Views" && len(m.evaluatedViewRows()) != 0 {
			return true, m.moveViewRowSelection(-1), nil
		}
		return true, m.moveSelection(-1), nil
	}
	switch m.surface {
	case "Tasks", "Usage":
		switch key {
		case "h", "[":
			groups := []string{store.GroupWaiting, store.GroupBacklog, store.GroupQueued, store.GroupWorking, store.GroupDone}
			index := 0
			for i, group := range groups {
				if group == m.taskGroup {
					index = i
				}
			}
			m.taskGroup = groups[moveIndex(index, -1, len(groups))]
			m.written.wrote(pieceTaskGroup)
			m.scroll = 0
			if tasks := narrowGroupTasks(m.board, m.taskGroup); len(tasks) > 0 {
				m.selectedTaskID = tasks[0].ID
			}
			return true, m, nil
		case "l", "]":
			groups := []string{store.GroupWaiting, store.GroupBacklog, store.GroupQueued, store.GroupWorking, store.GroupDone}
			index := 0
			for i, group := range groups {
				if group == m.taskGroup {
					index = i
				}
			}
			m.taskGroup = groups[moveIndex(index, 1, len(groups))]
			m.written.wrote(pieceTaskGroup)
			m.scroll = 0
			if tasks := narrowGroupTasks(m.board, m.taskGroup); len(tasks) > 0 {
				m.selectedTaskID = tasks[0].ID
			}
			return true, m, nil
		case "enter":
			next, cmd := m.inspectSelectedTask()
			return true, next, cmd
		case "q":
			next, cmd := m.mutateSelectedTask("queue-task")
			return true, next, cmd
		case "s":
			next, cmd := m.mutateSelectedTask("start-task")
			return true, next, cmd
		case "p":
			next, cmd := m.mutateSelectedTask("park-task")
			return true, next, cmd
		case "u":
			next, cmd := m.mutateSelectedTask("resume-task")
			return true, next, cmd
		case "x":
			next, cmd := m.mutateSelectedTask("cancel-task")
			return true, next, cmd
		case "a":
			next, cmd := m.attachSelectedTask()
			return true, next, cmd
		case "c":
			next, cmd := m.prepareCloseTask()
			return true, next, cmd
		case "t":
			next, cmd := m.replyToSelectedTask()
			return true, next, cmd
		case "d":
			next, cmd := m.replyToSelectedTaskDecision()
			return true, next, cmd
		}
	case "Results":
		if key == "enter" {
			next, cmd := m.inspectSelectedResult()
			return true, next, cmd
		}
		if key == "e" {
			next, cmd := m.exportSelectedResult()
			return true, next, cmd
		}
	case "Memory":
		if key == "enter" {
			next, cmd := m.inspectSelectedMemory()
			return true, next, cmd
		}
		if key == "e" {
			next, cmd := m.editSelectedMemory()
			return true, next, cmd
		}
	case "Skills":
		if key == "enter" {
			next, cmd := m.readSelectedSkill()
			return true, next, cmd
		}
		if key == "e" {
			next, cmd := m.editSelectedSkill()
			return true, next, cmd
		}
	case "Views":
		switch key {
		case "h", "left":
			return true, m.moveViewSelection(-1), nil
		case "l", "right":
			return true, m.moveViewSelection(1), nil
		case "[":
			return true, m.moveViewActionSelection(-1), nil
		case "]":
			return true, m.moveViewActionSelection(1), nil
		case "enter":
			next, cmd := m.evaluateSelectedView()
			return true, next, cmd
		case "v":
			next, cmd := m.invokeSelectedViewAction()
			return true, next, cmd
		}
	case "Connections":
		switch key {
		case "enter":
			next, cmd := m.inspectSelectedConnection()
			return true, next, cmd
		case "p":
			next, cmd := m.pauseResumeSelectedConnection(true)
			return true, next, cmd
		case "u":
			next, cmd := m.pauseResumeSelectedConnection(false)
			return true, next, cmd
		case "y":
			next, cmd := m.settleSelectedQuestion("allow")
			return true, next, cmd
		case "n":
			next, cmd := m.settleSelectedQuestion("decline")
			return true, next, cmd
		case "t":
			next, cmd := m.replyToSelectedQuestion()
			return true, next, cmd
		case "[":
			return true, m.moveQuestionSelection(-1), nil
		case "]":
			return true, m.moveQuestionSelection(1), nil
		}
	case "Routines":
		switch key {
		case "enter":
			next, cmd := m.inspectSelectedRoutine()
			return true, next, cmd
		case "r":
			next, cmd := m.runSelectedRoutine()
			return true, next, cmd
		case "p":
			next, cmd := m.pauseResumeSelectedRoutine(true)
			return true, next, cmd
		case "u":
			next, cmd := m.pauseResumeSelectedRoutine(false)
			return true, next, cmd
		}
	case "Thread":
		switch key {
		case "d":
			next, cmd := m.replyToSelectedMemoryDecision()
			return true, next, cmd
		case "t":
			m.replyTarget = threadReplyTarget()
			m.bodyFocus = false
			m.input.Focus()
			return true, m, nil
		}
	}
	return false, m, nil
}
