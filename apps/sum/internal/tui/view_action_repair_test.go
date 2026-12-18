package tui

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/douglasjarquin/sum/apps/sum/internal/connections/mcptest"
	"github.com/douglasjarquin/sum/apps/sum/internal/host"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func pressViewKey(t *testing.T, m model, key rune) (model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
	return next.(model), cmd
}

func newViewActionModel(t *testing.T, view store.View, evaluation *store.ViewEvaluation) model {
	t.Helper()
	m := model{
		surface: "Views", bodyFocus: true, input: newComposer(), outbox: filepath.Join(t.TempDir(), "outbox"),
		views: []store.View{view}, selectedViewName: view.Name, viewEvaluation: evaluation,
	}
	return m.reconcileSelections()
}

func TestD2ViewProviderQuestionActionTargetsFocusedRowWithoutSilentSettlement(t *testing.T) {
	view := store.View{Name: "provider-questions", Revision: 1, Spec: store.CustomViewSpec{Name: "provider-questions", Actions: []string{"answer_provider_question"}}}
	evaluation := &store.ViewEvaluation{View: view, Sections: []store.ViewSectionResult{{Source: "provider_questions", Rows: []map[string]any{
		{"question_id": "q-ship", "provider_request_id": "pr-ship", "provider_request_version": int64(1), "state": "pending"},
		{"question_id": "q-once", "provider_request_id": "pr-once", "provider_request_version": int64(2), "state": "pending"},
	}}}}
	m := newViewActionModel(t, view, evaluation)
	m.questions = []store.ProviderQuestion{
		{QuestionID: "q-ship", ProviderRequestID: "pr-ship", ProviderRequestVersion: 1, State: "pending", Choices: []string{"ship", "hold"}},
		{QuestionID: "q-once", ProviderRequestID: "pr-once", ProviderRequestVersion: 2, State: "pending", Choices: []string{"once", "always"}},
	}

	m, cmd := pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil {
		t.Fatalf("first-row view settlement reached the host: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
	if m.replyTarget.kind != replyProviderQuestion || m.replyTarget.questionID != "q-ship" || !m.replyTarget.requireOperation {
		t.Fatalf("first-row provider reply target was not explicit and exact: %+v", m.replyTarget)
	}
	if req, ok, _ := m.requestForReplyTarget("ship", "0123456789abcdef0123456789abcdef"); ok || req.Command != "" {
		t.Fatalf("view provider reply accepted an implicit allow operation: req=%+v ok=%t", req, ok)
	}
	if req, ok, _ := m.requestForReplyTarget("allow ship", "0123456789abcdef0123456789abcdef"); !ok || req.QuestionID != "q-ship" || req.QuestionOperation != "allow" || req.Choice != "ship" {
		t.Fatalf("explicit first-row reply did not preserve exact operation and choice: req=%+v ok=%t", req, ok)
	}

	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = next.(model)
	m, _ = pressViewKey(t, m, 'j')
	m, cmd = pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil {
		t.Fatalf("single-key view settlement reached the host: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
	if m.replyTarget.kind != replyProviderQuestion || m.replyTarget.questionID != "q-once" || m.replyTarget.providerRequestID != "pr-once" || m.replyTarget.providerRequestVersion != 2 {
		t.Fatalf("provider reply target did not use the focused second row: %+v", m.replyTarget)
	}
	if m.bodyFocus {
		t.Fatal("provider view action did not focus the composer for an explicit answer")
	}
	req, ok, usage := m.requestForReplyTarget("allow always", "0123456789abcdef0123456789abcdef")
	if !ok || req.QuestionID != "q-once" || req.ProviderRequestID != "pr-once" || req.ProviderRequestVersion != 2 || req.QuestionOperation != "allow" || req.Choice != "always" {
		t.Fatalf("explicit provider reply did not preserve exact row identity and chosen operation/choice: req=%+v ok=%t usage=%q", req, ok, usage)
	}
}

func TestD2ViewProviderQuestionActionRequiresExplicitChoiceEndToEnd(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-d2-view-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx := context.Background()
	databasePath := filepath.Join(dir, "state.sqlite")
	databaseFile, err := os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = databaseFile.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	task, err := database.CreateTask(ctx, "work", "provider-view-task", "Originating task", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	ledger := mcptest.NewLedger()
	fake := mcptest.NewNotion()
	fake.Hook = ledger.Hook
	t.Cleanup(fake.Close)
	connection, err := database.RegisterConnection(ctx, store.ConnectionSpec{Provider: "notion", AccountID: "acct-1", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: fake.URL(), SupportedActions: []string{"notion.update_page"}, EventCapabilities: []string{}}, 1001)
	if err != nil {
		t.Fatal(err)
	}
	raise := func(requestID string, version int64, choices []string, now int64) store.ProviderQuestion {
		t.Helper()
		question, created, err := database.RaiseProviderQuestion(ctx, store.ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: requestID, ProviderRequestVersion: version, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: choices, OriginatingTaskID: task.ID, PriorCompletedStepReceipts: jsontext.Value(`[]`)}, now)
		if err != nil || !created {
			t.Fatalf("raise provider question: %+v created=%t err=%v", question, created, err)
		}
		return question
	}
	ship := raise("pr-ship", 1, []string{"ship", "hold"}, 1002)
	once := raise("pr-once", 2, []string{"once", "always"}, 1003)
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { stopD2Host(t, h, done) }()
	seedD2Credential(t, dir, connection)
	socket := filepath.Join(dir, "host.sock")
	spec := store.CustomViewSpec{Name: "provider-view", Sections: []store.ViewSectionSpec{{Source: "provider_questions", Columns: []string{"state"}, Sort: "created_at", Limit: 10}}, Actions: []string{"answer_provider_question"}}
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "save-custom-view", Space: "work", RequestID: "save-provider-view", Name: "provider-view", ViewSpec: encoded}); err != nil {
		t.Fatal(err)
	}

	m := d2Client(socket, "work", filepath.Join(dir, "outbox"))
	m = refreshD2Client(t, m)
	m.surface = "Views"
	m.bodyFocus = true
	m = m.reconcileSelections()
	next, cmd := m.evaluateSelectedView()
	m = next
	m = driveD2Response(t, m, cmd)
	if m.viewEvaluation == nil || len(m.viewEvaluation.Sections) != 1 || len(m.viewEvaluation.Sections[0].Rows) != 2 {
		t.Fatalf("provider view evaluation: %+v", m.viewEvaluation)
	}
	m, _ = pressViewKey(t, m, 'j')
	m, cmd = pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil {
		t.Fatalf("single-key view settlement reached the host: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
	questions, err := protocol.Call(ctx, socket, protocol.Request{Command: "list-provider-questions", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]store.ProviderQuestion{}
	for _, question := range questions.ProviderQuestions {
		states[question.QuestionID] = question
	}
	if states[ship.QuestionID].State != "pending" || states[once.QuestionID].State != "pending" {
		t.Fatalf("single key settled a provider question: %+v", states)
	}
	if m.replyTarget.questionID != once.QuestionID || m.replyTarget.providerRequestID != once.ProviderRequestID || m.replyTarget.providerRequestVersion != once.ProviderRequestVersion {
		t.Fatalf("reply target did not preserve the focused exact provider request: target=%+v want %+v", m.replyTarget, once)
	}

	m = submitD2Text(t, m, "allow always")
	questions, err = protocol.Call(ctx, socket, protocol.Request{Command: "list-provider-questions", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	states = map[string]store.ProviderQuestion{}
	for _, question := range questions.ProviderQuestions {
		states[question.QuestionID] = question
	}
	if states[once.QuestionID].State != "allowed" || states[once.QuestionID].SettledChoice != "always" || states[ship.QuestionID].State != "pending" || states[ship.QuestionID].SettledChoice != "" {
		t.Fatalf("explicit focused answer did not settle only the chosen question/choice: %+v", states)
	}
}

func newTaskActionViewModel(t *testing.T) model {
	t.Helper()
	view := store.View{Name: "on-call", Revision: 1, Spec: store.CustomViewSpec{Name: "on-call", Actions: []string{"queue_task", "cancel_task"}}}
	evaluation := &store.ViewEvaluation{View: view, Sections: []store.ViewSectionResult{{Source: "tasks", Columns: []string{"id", "title"}, Rows: []map[string]any{
		{"id": int64(11), "title": "first", "revision": int64(1)},
		{"id": int64(22), "title": "second", "revision": int64(1)},
	}}}}
	return newViewActionModel(t, view, evaluation)
}

func TestD2ViewTaskCursorAndSelectedActionTargetFocusedRow(t *testing.T) {
	m := newTaskActionViewModel(t)
	m, _ = pressViewKey(t, m, 'j')
	rendered := strings.Join(m.renderViews(100), "\n")
	if !strings.Contains(rendered, "> id=22") || strings.Contains(rendered, "> id=11") {
		t.Fatalf("evaluated row cursor did not focus task 22:\n%s", rendered)
	}

	m, _ = pressViewKey(t, m, ']')
	if action := m.selectedViewAction(); action != "cancel_task" {
		t.Fatalf("action selection key did not select the second declared action: %q", action)
	}
	m, _ = pressViewKey(t, m, ']')
	if action := m.selectedViewAction(); action != "queue_task" {
		t.Fatalf("action selection did not cycle back to the first declared action: %q", action)
	}
	m, _ = pressViewKey(t, m, ']')
	m, cmd := pressViewKey(t, m, 'v')
	if cmd == nil || m.pending == nil {
		t.Fatalf("selected task action did not create a durable mutation: cmd=%t pending=%+v notice=%q", cmd != nil, m.pending, m.notice)
	}
	req := m.pending
	if req.Operation != "cancel_task" || req.TaskID != 22 || req.DecisionID != 0 || req.ResultID != 0 || req.QuestionID != "" || req.RoutineID != "" {
		t.Fatalf("selected view action did not target only task 22: %+v", req)
	}

	m = newTaskActionViewModel(t)
	m, _ = pressViewKey(t, m, 'j')
	m, cmd = pressViewKey(t, m, 'v')
	if cmd == nil || m.pending == nil || m.pending.Operation != "queue_task" || m.pending.TaskID != 22 {
		t.Fatalf("default queue action did not target focused task 22: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
}

func TestD2ViewDecisionActionsTargetExactTaskAndMemoryDecisions(t *testing.T) {
	view := store.View{Name: "decisions", Revision: 1, Spec: store.CustomViewSpec{Name: "decisions", Actions: []string{"answer_decision"}}}
	evaluation := &store.ViewEvaluation{View: view, Sections: []store.ViewSectionResult{{Source: "decisions", Rows: []map[string]any{
		{"id": "task:7", "type": "task", "task_id": int64(3), "state": "ready", "revision": int64(2), "target_revision": int64(0)},
		{"id": "memory:5", "type": "memory", "task_id": int64(0), "state": "pending", "revision": int64(4), "target_revision": int64(9)},
	}}}}
	m := newViewActionModel(t, view, evaluation)

	m, cmd := pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil {
		t.Fatalf("single-key task decision settlement reached the host: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
	if m.replyTarget.kind != replyTaskDecision || m.replyTarget.taskID != 3 || m.replyTarget.decisionID != 7 || m.replyTarget.revision != 2 {
		t.Fatalf("task decision reply target lost its exact identity: %+v", m.replyTarget)
	}
	req, ok, usage := m.requestForReplyTarget("yes, continue", "0123456789abcdef0123456789abcdef")
	if !ok || req.Command != "settle-decision" || req.TaskID != 3 || req.DecisionID != 7 || req.DecisionRevision != 2 || req.Text != "yes, continue" {
		t.Fatalf("explicit task decision answer did not use exact identity: req=%+v ok=%t usage=%q", req, ok, usage)
	}

	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = next.(model)
	m, _ = pressViewKey(t, m, 'j')
	m, cmd = pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil {
		t.Fatalf("single-key memory decision settlement reached the host: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
	if m.replyTarget.kind != replyMemoryDecision || m.replyTarget.decisionID != 5 || m.replyTarget.revision != 4 || m.replyTarget.targetRevision != 9 {
		t.Fatalf("memory decision reply target lost its exact identity: %+v", m.replyTarget)
	}
	req, ok, usage = m.requestForReplyTarget("accept", "0123456789abcdef0123456789abcdef")
	if !ok || req.Command != "accept-memory" || req.DecisionID != 5 || req.DecisionRevision != 4 || req.TargetRevision != 9 {
		t.Fatalf("explicit memory decision answer did not use exact identity: req=%+v ok=%t usage=%q", req, ok, usage)
	}
}

func TestD2ViewActionRefusesSourceMismatchInsteadOfAliasingIdentity(t *testing.T) {
	view := store.View{Name: "tasks", Revision: 1, Spec: store.CustomViewSpec{Name: "tasks", Actions: []string{"inspect_result"}}}
	evaluation := &store.ViewEvaluation{View: view, Sections: []store.ViewSectionResult{{Source: "tasks", Rows: []map[string]any{
		{"id": int64(11), "revision": int64(1)},
	}}}}
	m := newViewActionModel(t, view, evaluation)
	m, cmd := pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil {
		t.Fatalf("mismatched view action reached the host: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
	if !strings.Contains(m.notice, "does not apply") {
		t.Fatalf("mismatched view action did not fail closed honestly: %q", m.notice)
	}
}

func TestD2ViewRowCursorSurvivesEvaluationRefreshAndResize(t *testing.T) {
	m := newTaskActionViewModel(t)
	m, _ = pressViewKey(t, m, 'j')
	m, _ = pressViewKey(t, m, ']')
	focused, ok := m.focusedEvaluatedViewRow()
	if !ok || strictNumberCellMust(t, focused.row, "id") != 22 {
		t.Fatalf("initial focused row %+v ok=%t", focused, ok)
	}
	rowKey := m.selectedViewRowKey
	actionIndex := m.selectedViewActionIndex
	view := m.viewEvaluation.View
	m.viewEvaluation = &store.ViewEvaluation{View: view, Sections: []store.ViewSectionResult{{Source: "tasks", Columns: []string{"id", "title"}, Rows: []map[string]any{
		{"id": int64(22), "title": "second refreshed", "revision": int64(2)},
		{"id": int64(11), "title": "first refreshed", "revision": int64(2)},
	}}}}
	m = m.reconcileSelections()
	next, _ := m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	m = next.(model)
	if m.selectedViewRowKey != rowKey || m.selectedViewActionIndex != actionIndex {
		t.Fatalf("refresh/resize moved row or action focus: key %q want %q action %d want %d", m.selectedViewRowKey, rowKey, m.selectedViewActionIndex, actionIndex)
	}
	focused, ok = m.focusedEvaluatedViewRow()
	if !ok || strictNumberCellMust(t, focused.row, "id") != 22 {
		t.Fatalf("refresh/resize did not preserve task 22 focus: %+v ok=%t", focused, ok)
	}
}

func strictNumberCellMust(t *testing.T, row map[string]any, key string) int64 {
	t.Helper()
	value, ok := strictNumberCell(row, key)
	if !ok {
		t.Fatalf("row missing numeric %s: %+v", key, row)
	}
	return value
}

func TestD2ViewActionSourceAndIdentityFailClosed(t *testing.T) {
	view := store.View{Name: "tasks", Revision: 1, Spec: store.CustomViewSpec{Name: "tasks", Actions: []string{"answer_decision"}}}
	evaluation := &store.ViewEvaluation{View: view, Sections: []store.ViewSectionResult{{Source: "tasks", Rows: []map[string]any{{"id": int64(11), "revision": int64(1)}}}}}
	m := newViewActionModel(t, view, evaluation)
	m, cmd := pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil || m.replyTarget.kind != replyThread || !strings.Contains(m.notice, "does not apply") {
		t.Fatalf("task row decision action did not fail closed: cmd=%t pending=%+v target=%+v notice=%q", cmd != nil, m.pending, m.replyTarget, m.notice)
	}

	view.Spec.Actions = []string{"queue_task"}
	badTaskEvaluation := &store.ViewEvaluation{View: view, Sections: []store.ViewSectionResult{{Source: "tasks", Rows: []map[string]any{{"id": "11", "revision": int64(1)}}}}}
	m = newViewActionModel(t, view, badTaskEvaluation)
	m, cmd = pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil || !strings.Contains(m.notice, "missing exact task identity") {
		t.Fatalf("string task identity did not fail closed: cmd=%t pending=%+v notice=%q", cmd != nil, m.pending, m.notice)
	}

	view.Spec.Actions = []string{"answer_decision"}
	badEvaluation := &store.ViewEvaluation{View: view, Sections: []store.ViewSectionResult{{Source: "decisions", Rows: []map[string]any{
		{"id": "task:not-a-number", "type": "task", "task_id": int64(3), "state": "ready", "revision": int64(2)},
	}}}}
	m = newViewActionModel(t, view, badEvaluation)
	m, cmd = pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil || m.replyTarget.kind != replyThread || !strings.Contains(m.notice, "missing exact decision identity") {
		t.Fatalf("malformed decision identity did not fail closed: cmd=%t pending=%+v target=%+v notice=%q", cmd != nil, m.pending, m.replyTarget, m.notice)
	}
}

func TestD2ViewResultAndRoutineActionsPopulateOnlyExactTarget(t *testing.T) {
	resultView := store.View{Name: "results", Revision: 1, Spec: store.CustomViewSpec{Name: "results", Actions: []string{"inspect_result"}}}
	resultEvaluation := &store.ViewEvaluation{View: resultView, Sections: []store.ViewSectionResult{{Source: "results", Rows: []map[string]any{{"id": int64(33), "task_id": int64(11), "revision": int64(2)}}}}}
	m := newViewActionModel(t, resultView, resultEvaluation)
	m, cmd := pressViewKey(t, m, 'v')
	if cmd == nil || m.pending == nil || m.pending.ResultID != 33 || m.pending.TaskID != 0 || m.pending.DecisionID != 0 || m.pending.RoutineID != "" {
		t.Fatalf("result view action aliased identity: cmd=%t pending=%+v", cmd != nil, m.pending)
	}

	routineView := store.View{Name: "routines", Revision: 1, Spec: store.CustomViewSpec{Name: "routines", Actions: []string{"pause_routine"}}}
	routineEvaluation := &store.ViewEvaluation{View: routineView, Sections: []store.ViewSectionResult{{Source: "routines", Rows: []map[string]any{{"routine_id": "rt-1", "current_revision": int64(3), "id": int64(99)}}}}}
	m = newViewActionModel(t, routineView, routineEvaluation)
	m, cmd = pressViewKey(t, m, 'v')
	if cmd == nil || m.pending == nil || m.pending.RoutineID != "rt-1" || m.pending.TargetRevision != 3 || m.pending.TaskID != 0 || m.pending.DecisionID != 0 || m.pending.ResultID != 0 {
		t.Fatalf("routine view action aliased identity or lost revision: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
}

func TestD2ProviderQuestionSoleAllowDeclineUsesDeclineChoice(t *testing.T) {
	question := store.ProviderQuestion{QuestionID: "pq", ProviderRequestID: "pr", ProviderRequestVersion: 2, State: "pending", Choices: []string{"allow"}}
	choice, ok := providerQuestionChoice(question, "decline")
	if !ok || choice != "decline" {
		t.Fatalf("sole allow decline choice %q ok=%t", choice, ok)
	}
	m := model{questions: []store.ProviderQuestion{question}, selectedQuestionID: "pq", outbox: filepath.Join(t.TempDir(), "outbox")}
	next, cmd := m.settleSelectedQuestion("decline")
	m = next
	if cmd == nil || m.pending == nil || m.pending.Choice != "decline" || m.pending.QuestionOperation != "decline" {
		t.Fatalf("decline on a sole allow choice did not submit an honest decline: cmd=%t pending=%+v notice=%q", cmd != nil, m.pending, m.notice)
	}
	question.Choices = []string{"once"}
	if choice, ok = providerQuestionChoice(question, "decline"); ok || choice != "" {
		t.Fatalf("decline reused a sole non-decline choice %q", choice)
	}
}

func TestD2QuickKeyDeclineSoleAllowChoiceRecordsDeclineEndToEnd(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-d2-decline-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx := context.Background()
	databasePath := filepath.Join(dir, "state.sqlite")
	databaseFile, err := os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = databaseFile.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	ledger := mcptest.NewLedger()
	fake := mcptest.NewNotion()
	fake.Hook = ledger.Hook
	t.Cleanup(fake.Close)
	connection, err := database.RegisterConnection(ctx, store.ConnectionSpec{Provider: "notion", AccountID: "acct-1", AccountLabel: "Research", WorkspaceID: "ws-1", WorkspaceLabel: "Workspace", ServerURL: fake.URL(), SupportedActions: []string{"notion.update_page"}, EventCapabilities: []string{}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	question, created, err := database.RaiseProviderQuestion(ctx, store.ProviderQuestionInput{ConnectionID: connection.ConnectionID, ProviderRequestID: "sole-allow-request", ProviderRequestVersion: 1, ProviderAction: "notion.confirm_write", Target: jsontext.Value(`{"page_id":"page-1"}`), Choices: []string{"allow"}, PriorCompletedStepReceipts: jsontext.Value(`[]`)}, 1001)
	if err != nil || !created {
		t.Fatalf("raise sole-allow question: %+v created=%t err=%v", question, created, err)
	}
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { stopD2Host(t, h, done) }()
	seedD2Credential(t, dir, connection)

	m := d2Client(filepath.Join(dir, "host.sock"), "work", filepath.Join(dir, "outbox"))
	m = refreshD2Client(t, m)
	m.surface = "Connections"
	m.bodyFocus = true
	m = m.reconcileSelections()
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	m = next.(model)
	if cmd == nil || m.pending == nil || m.pending.QuestionOperation != "decline" || m.pending.Choice != "decline" {
		t.Fatalf("quick decline did not submit an honest decline: cmd=%t pending=%+v notice=%q", cmd != nil, m.pending, m.notice)
	}
	result := cmd().(response)
	if result.err != nil {
		t.Fatal(result.err)
	}
	nextModel, follow := m.Update(result)
	m = nextModel.(model)
	if follow != nil {
		m = driveD2Response(t, m, follow)
	}
	questions, err := protocol.Call(ctx, filepath.Join(dir, "host.sock"), protocol.Request{Command: "list-provider-questions", Space: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if len(questions.ProviderQuestions) != 1 || questions.ProviderQuestions[0].State != "declined" || questions.ProviderQuestions[0].SettledChoice != "decline" {
		t.Fatalf("sole-allow quick decline did not persist an honest decline: %+v", questions.ProviderQuestions)
	}
}

func TestD2ViewDecisionActionsRequireExplicitAnswerEndToEnd(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sum-tui-d2-decision-view-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx := context.Background()
	databasePath := filepath.Join(dir, "state.sqlite")
	databaseFile, err := os.OpenFile(databasePath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = databaseFile.Close(); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	task, err := database.CreateTask(ctx, "work", "decision-view-task", "Originating task", "on-request", 1000)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := database.OpenDecision(ctx, "work", task.ID, 1001, "continue?")
	if err != nil || len(updated.Decisions) != 1 {
		t.Fatalf("open task decision: %+v decisions=%+v err=%v", updated, updated.Decisions, err)
	}
	taskDecision := updated.Decisions[0]
	if err = database.Close(); err != nil {
		t.Fatal(err)
	}
	h, err := host.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve() }()
	defer func() { stopD2Host(t, h, done) }()
	socket := filepath.Join(dir, "host.sock")
	proposed, err := protocol.Call(ctx, socket, protocol.Request{Command: "propose-memory", Space: "work", RequestID: "memory-view-proposal", Name: "preferences", Text: "Prefer concise summaries"})
	if err != nil || proposed.Decision == nil {
		t.Fatalf("propose memory: %+v err=%v", proposed, err)
	}
	memoryDecision := proposed.Decision
	spec := store.CustomViewSpec{Name: "decision-view", Sections: []store.ViewSectionSpec{{Source: "decisions", Columns: []string{"state"}, Filters: store.ViewFilters{PendingOnly: true}, Sort: "id", Limit: 10}}, Actions: []string{"answer_decision"}}
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = protocol.Call(ctx, socket, protocol.Request{Command: "save-custom-view", Space: "work", RequestID: "save-decision-view", Name: "decision-view", ViewSpec: encoded}); err != nil {
		t.Fatal(err)
	}

	m := d2Client(socket, "work", filepath.Join(dir, "outbox"))
	m = refreshD2Client(t, m)
	m.surface = "Views"
	m.bodyFocus = true
	m = m.reconcileSelections()
	evaluate := func() {
		t.Helper()
		next, cmd := m.evaluateSelectedView()
		m = next
		m = driveD2Response(t, m, cmd)
	}
	evaluate()
	if m.viewEvaluation == nil || len(m.viewEvaluation.Sections) != 1 || len(m.viewEvaluation.Sections[0].Rows) != 2 {
		t.Fatalf("decision view evaluation: %+v", m.viewEvaluation)
	}
	m, cmd := pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil {
		t.Fatalf("single-key decision settlement reached the host: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
	if m.replyTarget.kind != replyMemoryDecision || m.replyTarget.decisionID != memoryDecision.ID || m.replyTarget.revision != memoryDecision.Revision || m.replyTarget.targetRevision != memoryDecision.TargetRevision {
		t.Fatalf("memory decision reply target did not preserve exact identity: %+v want %+v", m.replyTarget, memoryDecision)
	}
	m = submitD2Text(t, m, "accept")
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = next.(model)
	snapshot, err := protocol.Call(ctx, socket, protocol.Request{Command: "snapshot", Space: "work"})
	if err != nil || snapshot.Snapshot == nil {
		t.Fatalf("snapshot after memory answer: %+v err=%v", snapshot, err)
	}
	if len(snapshot.Snapshot.Memory) != 1 || snapshot.Snapshot.Memory[0].Content != "Prefer concise summaries" {
		t.Fatalf("explicit memory answer did not accept the focused memory decision: %+v", snapshot.Snapshot)
	}

	evaluate()
	if m.viewEvaluation == nil || len(m.viewEvaluation.Sections) != 1 || len(m.viewEvaluation.Sections[0].Rows) != 1 {
		t.Fatalf("pending decision view after memory answer: %+v", m.viewEvaluation)
	}
	m, cmd = pressViewKey(t, m, 'v')
	if cmd != nil || m.pending != nil {
		t.Fatalf("single-key task decision settlement reached the host: cmd=%t pending=%+v", cmd != nil, m.pending)
	}
	if m.replyTarget.kind != replyTaskDecision || m.replyTarget.taskID != task.ID || m.replyTarget.decisionID != taskDecision.ID || m.replyTarget.revision != taskDecision.Revision {
		t.Fatalf("task decision reply target did not preserve exact identity: %+v want task=%d decision=%+v", m.replyTarget, task.ID, taskDecision)
	}
	m = submitD2Text(t, m, "yes, continue")
	inspected, err := protocol.Call(ctx, socket, protocol.Request{Command: "inspect-task", Space: "work", TaskID: task.ID})
	if err != nil || inspected.Task == nil || len(inspected.Task.Decisions) != 1 || inspected.Task.Decisions[0].State != "settled" || inspected.Task.Decisions[0].Answer != "yes, continue" {
		t.Fatalf("explicit task answer did not settle the focused task decision: %+v err=%v", inspected.Task, err)
	}
}
