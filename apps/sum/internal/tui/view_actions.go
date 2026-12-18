package tui

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

type evaluatedViewRow struct {
	sectionIndex int
	rowIndex     int
	source       string
	key          string
	row          map[string]any
}

func strictNumberCell(row map[string]any, key string) (int64, bool) {
	value, present := row[key]
	if !present {
		return 0, false
	}
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case float64:
		const int64Range = 9223372036854775808.0
		if typed == math.Trunc(typed) && typed >= -int64Range && typed < int64Range {
			return int64(typed), true
		}
	case json.Number:
		parsed, err := typed.Int64()
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func strictStringCell(row map[string]any, key string) (string, bool) {
	value, present := row[key]
	if !present {
		return "", false
	}
	text, ok := value.(string)
	if !ok || text == "" {
		return "", false
	}
	return text, true
}

func viewRowEntityKey(source string, row map[string]any) string {
	switch source {
	case "tasks", "results":
		if id, ok := strictNumberCell(row, "id"); ok && id > 0 {
			return strconv.FormatInt(id, 10)
		}
	case "decisions":
		if id, ok := strictStringCell(row, "id"); ok {
			return id
		}
	case "provider_questions":
		questionID, questionOK := strictStringCell(row, "question_id")
		providerRequestID, requestOK := strictStringCell(row, "provider_request_id")
		version, versionOK := strictNumberCell(row, "provider_request_version")
		if questionOK && requestOK && versionOK && version > 0 {
			return strconv.Quote(questionID) + "\x00" + strconv.Quote(providerRequestID) + "\x00" + strconv.FormatInt(version, 10)
		}
	case "routines":
		if routineID, ok := strictStringCell(row, "routine_id"); ok {
			return routineID
		}
	}
	return ""
}

func evaluatedViewRowKey(sectionIndex, rowIndex int, source string, row map[string]any) string {
	entity := viewRowEntityKey(source, row)
	if entity == "" {
		entity = "row-" + strconv.Itoa(rowIndex)
	}
	return strconv.Itoa(sectionIndex) + "\x00" + source + "\x00" + entity
}

func (m model) evaluatedViewRows() []evaluatedViewRow {
	if m.viewEvaluation == nil || m.viewEvaluation.View.Name != m.selectedViewName {
		return nil
	}
	rows := make([]evaluatedViewRow, 0)
	for sectionIndex, section := range m.viewEvaluation.Sections {
		for rowIndex, row := range section.Rows {
			rows = append(rows, evaluatedViewRow{
				sectionIndex: sectionIndex,
				rowIndex:     rowIndex,
				source:       section.Source,
				key:          evaluatedViewRowKey(sectionIndex, rowIndex, section.Source, row),
				row:          row,
			})
		}
	}
	return rows
}

func (m model) focusedEvaluatedViewRow() (evaluatedViewRow, bool) {
	rows := m.evaluatedViewRows()
	if len(rows) == 0 {
		return evaluatedViewRow{}, false
	}
	if m.selectedViewRowKey == "" {
		return rows[0], true
	}
	for _, row := range rows {
		if row.key == m.selectedViewRowKey {
			return row, true
		}
	}
	return rows[0], true
}

func (m model) moveViewRowSelection(delta int) model {
	rows := m.evaluatedViewRows()
	if len(rows) == 0 {
		return m
	}
	index := 0
	for i, row := range rows {
		if row.key == m.selectedViewRowKey {
			index = i
			break
		}
	}
	m.selectedViewRowKey = rows[moveIndex(index, delta, len(rows))].key
	return m
}

func (m model) moveViewSelection(delta int) model {
	ids := make([]string, 0, len(m.views))
	for _, view := range m.views {
		ids = append(ids, view.Name)
	}
	next := moveStringID(ids, m.selectedViewName, delta)
	if next != m.selectedViewName {
		m.selectedViewName = next
		m.selectedViewRowKey = ""
		m.selectedViewActionIndex = 0
		m.scroll = 0
	}
	return m
}

func (m model) moveViewActionSelection(delta int) model {
	view := m.selectedView()
	if view == nil || len(view.Spec.Actions) == 0 {
		return m
	}
	index := m.selectedViewActionIndex
	if index < 0 || index >= len(view.Spec.Actions) {
		index = 0
	}
	m.selectedViewActionIndex = (index + delta + len(view.Spec.Actions)) % len(view.Spec.Actions)
	return m
}

func (m model) selectedViewAction() string {
	view := m.selectedView()
	if view == nil || len(view.Spec.Actions) == 0 {
		return ""
	}
	if m.selectedViewActionIndex >= 0 && m.selectedViewActionIndex < len(view.Spec.Actions) {
		return view.Spec.Actions[m.selectedViewActionIndex]
	}
	return view.Spec.Actions[0]
}

func viewActionSource(operation string) string {
	switch operation {
	case "queue_task", "park_task", "resume_task", "cancel_task", "attach_worker":
		return "tasks"
	case "answer_decision":
		return "decisions"
	case "answer_provider_question":
		return "provider_questions"
	case "inspect_result":
		return "results"
	case "run_routine", "pause_routine", "resume_routine":
		return "routines"
	default:
		return ""
	}
}

type decisionViewIdentity struct {
	kind           string
	decisionID     int64
	taskID         int64
	revision       int64
	targetRevision int64
}

func parseDecisionViewRow(row map[string]any) (decisionViewIdentity, bool) {
	identity := decisionViewIdentity{}
	rawID, ok := strictStringCell(row, "id")
	if !ok {
		return identity, false
	}
	kind, idText, found := strings.Cut(rawID, ":")
	if !found || (kind != "task" && kind != "memory") {
		return identity, false
	}
	decisionID, err := strconv.ParseInt(idText, 10, 64)
	if err != nil || decisionID <= 0 {
		return identity, false
	}
	if rowType, present := row["type"]; present {
		text, ok := rowType.(string)
		if !ok || text != kind {
			return identity, false
		}
	}
	if _, present := row["decision_id"]; present {
		numericID, ok := strictNumberCell(row, "decision_id")
		if !ok || numericID != decisionID {
			return identity, false
		}
	}
	taskID, ok := strictNumberCell(row, "task_id")
	if !ok || (kind == "task" && taskID <= 0) || (kind == "memory" && taskID != 0) {
		return identity, false
	}
	revision, ok := strictNumberCell(row, "revision")
	if !ok || revision <= 0 {
		return identity, false
	}
	targetRevision := int64(0)
	if kind == "memory" {
		var targetOK bool
		targetRevision, targetOK = strictNumberCell(row, "target_revision")
		if !targetOK || targetRevision < 0 {
			return identity, false
		}
	}
	return decisionViewIdentity{kind: kind, decisionID: decisionID, taskID: taskID, revision: revision, targetRevision: targetRevision}, true
}

type providerQuestionViewIdentity struct {
	questionID             string
	providerRequestID      string
	providerRequestVersion int64
}

func parseProviderQuestionViewRow(row map[string]any) (providerQuestionViewIdentity, bool) {
	identity := providerQuestionViewIdentity{}
	questionID, questionOK := strictStringCell(row, "question_id")
	providerRequestID, requestOK := strictStringCell(row, "provider_request_id")
	version, versionOK := strictNumberCell(row, "provider_request_version")
	if !questionOK || !requestOK || !versionOK || version <= 0 {
		return identity, false
	}
	identity.questionID = questionID
	identity.providerRequestID = providerRequestID
	identity.providerRequestVersion = version
	return identity, true
}

func (m model) replyToViewDecision(row map[string]any) (model, tea.Cmd) {
	identity, ok := parseDecisionViewRow(row)
	if !ok {
		m.notice = "Focused decision row is missing exact decision identity"
		return m, nil
	}
	if identity.kind == "task" {
		m.replyTarget = replyTarget{kind: replyTaskDecision, taskID: identity.taskID, decisionID: identity.decisionID, revision: identity.revision}
		m.notice = "Type the task decision answer, then Enter"
	} else {
		m.replyTarget = replyTarget{kind: replyMemoryDecision, decisionID: identity.decisionID, revision: identity.revision, targetRevision: identity.targetRevision}
		m.notice = "Type accept or reject, then Enter"
	}
	m.bodyFocus = false
	m.input.Focus()
	return m, nil
}

func (m model) replyToViewProviderQuestion(row map[string]any) (model, tea.Cmd) {
	identity, ok := parseProviderQuestionViewRow(row)
	if !ok {
		m.notice = "Focused provider question row is missing exact request identity"
		return m, nil
	}
	m.replyTarget = replyTarget{kind: replyProviderQuestion, questionID: identity.questionID, providerRequestID: identity.providerRequestID, providerRequestVersion: identity.providerRequestVersion, requireOperation: true}
	m.bodyFocus = false
	m.input.Focus()
	m.notice = "Type allow or decline followed by an exact provider choice, then Enter"
	return m, nil
}

func (m model) invokeSelectedViewAction() (model, tea.Cmd) {
	view := m.selectedView()
	if view == nil || len(view.Spec.Actions) == 0 {
		m.notice = "Focused view declares no action"
		return m, nil
	}
	operation := m.selectedViewAction()
	if operation == "" {
		m.notice = "Focused view declares no action"
		return m, nil
	}
	if m.viewEvaluation == nil || m.viewEvaluation.View.Name != view.Name {
		m.notice = "Evaluate the focused view before invoking an action"
		return m, nil
	}
	focused, ok := m.focusedEvaluatedViewRow()
	if !ok {
		m.notice = "Focused view evaluation has no rows"
		return m, nil
	}
	requiredSource := viewActionSource(operation)
	if requiredSource == "" {
		m.notice = "Unknown view action " + operation
		return m, nil
	}
	if focused.source != requiredSource {
		m.notice = fmt.Sprintf("%s does not apply to %s rows", operation, focused.source)
		return m, nil
	}
	if operation == "answer_decision" {
		return m.replyToViewDecision(focused.row)
	}
	if operation == "answer_provider_question" {
		return m.replyToViewProviderQuestion(focused.row)
	}
	req := protocol.Request{Command: "invoke-view-action", Space: m.space, Name: view.Name, Operation: operation}
	switch requiredSource {
	case "tasks":
		taskID, valid := strictNumberCell(focused.row, "id")
		if !valid || taskID <= 0 {
			m.notice = "Focused task row is missing exact task identity"
			return m, nil
		}
		req.TaskID = taskID
		switch operation {
		case "queue_task", "park_task", "resume_task", "cancel_task":
			revision, revisionOK := strictNumberCell(focused.row, "revision")
			if !revisionOK || revision <= 0 {
				m.notice = "Focused task row is missing the displayed positive task revision"
				return m, nil
			}
			req.ExpectedRevision = revision
		}
	case "results":
		resultID, valid := strictNumberCell(focused.row, "id")
		if !valid || resultID <= 0 {
			m.notice = "Focused result row is missing exact result identity"
			return m, nil
		}
		req.ResultID = resultID
	case "routines":
		routineID, valid := strictStringCell(focused.row, "routine_id")
		if !valid {
			m.notice = "Focused routine row is missing exact routine identity"
			return m, nil
		}
		revision, revisionOK := strictNumberCell(focused.row, "current_revision")
		if !revisionOK || revision < 0 {
			m.notice = "Focused routine row is missing exact routine revision"
			return m, nil
		}
		req.RoutineID = routineID
		req.TargetRevision = revision
	}
	requestID, err := newRequestID()
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	req.RequestID = requestID
	return m.beginMutation(req)
}
