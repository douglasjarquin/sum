package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type View struct {
	Name        string         `json:"name"`
	KindFilter  string         `json:"kind_filter"`
	Revision    int64          `json:"revision"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	Spec        CustomViewSpec `json:"spec"`
	CreatedBy   string         `json:"created_by,omitempty"`
	UpdatedBy   string         `json:"updated_by,omitempty"`
	UpdatedAt   int64          `json:"updated_at,omitempty"`
}

type CustomViewSpec struct {
	Name        string            `json:"name"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Sections    []ViewSectionSpec `json:"sections"`
	Actions     []string          `json:"actions"`
}

type ViewSectionSpec struct {
	Source  string      `json:"source"`
	Title   string      `json:"title,omitempty"`
	Filters ViewFilters `json:"filters,omitempty"`
	Columns []string    `json:"columns,omitempty"`
	Sort    string      `json:"sort,omitempty"`
	Limit   int64       `json:"limit,omitempty"`
}

type ViewFilters struct {
	Lifecycle     string   `json:"lifecycle,omitempty"`
	Lifecycles    []string `json:"lifecycles,omitempty"`
	Activity      string   `json:"activity,omitempty"`
	Group         string   `json:"group,omitempty"`
	Space         string   `json:"space,omitempty"`
	Kind          string   `json:"kind,omitempty"`
	EvidenceClass string   `json:"evidence_class,omitempty"`
	State         string   `json:"state,omitempty"`
	States        []string `json:"states,omitempty"`
	PendingOnly   bool     `json:"pending_only,omitempty"`
	TaskID        int64    `json:"task_id,omitempty"`
	LatestBrief   bool     `json:"latest_brief,omitempty"`
}

type ViewEvaluation struct {
	View     View                `json:"view"`
	Sections []ViewSectionResult `json:"sections"`
}

type ViewSectionResult struct {
	Source  string           `json:"source"`
	Title   string           `json:"title,omitempty"`
	Columns []string         `json:"columns"`
	Rows    []map[string]any `json:"rows"`
}

var viewActionAllowlist = map[string]bool{
	"queue_task": true, "park_task": true, "resume_task": true, "cancel_task": true,
	"attach_worker": true, "answer_decision": true, "answer_provider_question": true,
	"inspect_result": true, "run_routine": true, "pause_routine": true, "resume_routine": true,
}

var viewColumnAllowlist = map[string][]string{
	"tasks":              {"id", "title", "lifecycle", "activity", "start_policy", "parked", "backlog_since", "started_at", "closed_at", "closure_authority", "closure_evidence", "factory_repo", "factory_issue", "ready_decision", "held", "blocked", "group", "writer", "revision"},
	"decisions":          {"id", "decision_id", "type", "task_id", "name", "prompt", "content", "state", "revision", "target_revision", "answer"},
	"provider_questions": {"question_id", "connection_id", "account_epoch", "provider", "provider_request_id", "provider_request_version", "provider_action", "originating_task_id", "originating_run_id", "originating_step_id", "state", "settled_choice", "settled_by", "settled_at", "expires_at", "created_at", "updated_at"},
	"results":            {"id", "kind", "content", "origin", "artifact_host", "artifact_path", "revision", "evidence_class", "task_id", "attempt_id", "work_intent_id", "checks", "source_refs", "produced_by", "produced_at", "candidate_sha"},
	"routines":           {"routine_id", "space", "name", "state", "current_revision", "next_fire_at", "last_planned_at", "paused_at", "deleted_at", "created_at", "updated_at"},
}

var viewDefaultColumns = map[string][]string{
	"tasks":              {"id", "title", "lifecycle", "activity", "group", "writer"},
	"decisions":          {"id", "type", "state", "name", "prompt", "task_id", "revision"},
	"provider_questions": {"question_id", "connection_id", "provider_action", "state", "expires_at"},
	"results":            {"id", "kind", "evidence_class", "origin", "revision"},
	"routines":           {"routine_id", "name", "state", "next_fire_at"},
}

var viewDefaultSort = map[string]string{
	"tasks": "id", "decisions": "id", "provider_questions": "created_at", "results": "id", "routines": "created_at",
}

var viewActionIdentityColumns = map[string][]string{
	"tasks":              {"id", "revision"},
	"decisions":          {"id", "decision_id", "type", "task_id", "revision", "target_revision"},
	"provider_questions": {"question_id", "provider_request_id", "provider_request_version"},
	"results":            {"id", "revision"},
	"routines":           {"routine_id", "current_revision"},
}

func ValidViewAction(action string) bool { return viewActionAllowlist[action] }

func cloneStrings(values []string) []string { return append([]string{}, values...) }

func columnAllowed(source, column string) bool {
	return slices.Contains(viewColumnAllowlist[source], column)
}

func filterValues(single string, many []string) []string {
	values := cloneStrings(many)
	if single != "" && !slices.Contains(values, single) {
		values = append(values, single)
	}
	return values
}

func validateFilterStrings(name string, values []string, allowed ...string) error {
	if len(values) > 16 {
		return errors.New(name + " filter is bounded to 16 values")
	}
	for _, value := range values {
		if value == "" || len(value) > 128 {
			return errors.New(name + " filter values must be bounded and non-empty")
		}
		if len(allowed) != 0 && !slices.Contains(allowed, value) {
			return fmt.Errorf("unknown %s filter value %q", name, value)
		}
	}
	return nil
}

func validateSectionFilters(source string, filters ViewFilters) error {
	lifecycles := filterValues(filters.Lifecycle, filters.Lifecycles)
	states := filterValues(filters.State, filters.States)
	if err := validateFilterStrings("lifecycle", lifecycles, "open", "active", "done", "dropped"); err != nil {
		return err
	}
	if err := validateFilterStrings("state", states); err != nil {
		return err
	}
	if filters.Activity != "" {
		if err := validateFilterStrings("activity", []string{filters.Activity}, "idle", "starting", "running", "interrupted", "blocked", "error", "done"); err != nil {
			return err
		}
	}
	if filters.Group != "" {
		if err := validateFilterStrings("group", []string{filters.Group}, GroupWaiting, GroupBacklog, GroupQueued, GroupWorking, GroupDone, GroupHistory); err != nil {
			return err
		}
	}
	if filters.Kind != "" && !validKind(filters.Kind) {
		return fmt.Errorf("unknown result kind filter %q", filters.Kind)
	}
	if filters.EvidenceClass != "" && !validEvidenceClass(filters.EvidenceClass) {
		return fmt.Errorf("unknown result evidence class filter %q", filters.EvidenceClass)
	}
	if filters.TaskID < 0 {
		return errors.New("task filter cannot be negative")
	}
	switch source {
	case "tasks":
		if len(states) != 0 || filters.Kind != "" || filters.EvidenceClass != "" || filters.PendingOnly || filters.TaskID != 0 || filters.LatestBrief {
			return errors.New("task view filters are limited to lifecycle, activity, group, and space")
		}
	case "decisions":
		if len(lifecycles) != 0 || filters.Activity != "" || filters.Group != "" || filters.Kind != "" || filters.EvidenceClass != "" || filters.TaskID != 0 || filters.LatestBrief {
			return errors.New("decision view filters are limited to state, pending_only, and space")
		}
		if err := validateFilterStrings("decision state", states, "pending", "accepted", "rejected", "ready", "settled"); err != nil {
			return err
		}
	case "provider_questions":
		if len(lifecycles) != 0 || filters.Activity != "" || filters.Group != "" || filters.Kind != "" || filters.EvidenceClass != "" || filters.LatestBrief {
			return errors.New("provider question view filters are limited to state, pending_only, originating task, and space")
		}
		if err := validateFilterStrings("provider question state", states, "pending", "allowed", "declined", "expired", "invalidated"); err != nil {
			return err
		}
	case "results":
		if len(lifecycles) != 0 || len(states) != 0 || filters.Activity != "" || filters.Group != "" || filters.PendingOnly {
			return errors.New("result view filters are limited to kind, evidence_class, task, latest_brief, and space")
		}
		if filters.Kind != "" && !validKind(filters.Kind) {
			return fmt.Errorf("unknown result kind filter %q", filters.Kind)
		}
		if filters.EvidenceClass != "" && !validEvidenceClass(filters.EvidenceClass) {
			return fmt.Errorf("unknown result evidence-class filter %q", filters.EvidenceClass)
		}
	case "routines":
		if len(lifecycles) != 0 || filters.Activity != "" || filters.Group != "" || filters.Kind != "" || filters.EvidenceClass != "" || filters.PendingOnly || filters.TaskID != 0 || filters.LatestBrief {
			return errors.New("routine view filters are limited to state and space")
		}
		for _, state := range states {
			if state != RoutineDraft && state != RoutineEnabled && state != RoutinePaused && state != RoutineDeleted {
				return fmt.Errorf("unknown routine state filter %q", state)
			}
		}
	}
	return nil
}

func validateViewSpace(scopeSpace string, spec CustomViewSpec) error {
	for _, section := range spec.Sections {
		if section.Filters.Space != "" && section.Filters.Space != scopeSpace {
			return errors.New("custom view space filter cannot escape its saved space")
		}
	}
	return nil
}

func validateCustomViewSpec(space, name string, spec *CustomViewSpec) error {
	if spec == nil {
		return errors.New("custom view spec is required")
	}
	if spec.Name == "" {
		spec.Name = name
	}
	if spec.Name != name || len(spec.Name) > 128 || len(spec.Title) > 256 || len(spec.Description) > 4096 {
		return errors.New("custom view name, title, and description must match the command and stay bounded")
	}
	if len(spec.Sections) == 0 || len(spec.Sections) > 8 {
		return errors.New("custom view requires one to eight declarative sections")
	}
	if len(spec.Actions) > 8 {
		return errors.New("custom view actions are bounded to eight")
	}
	seenActions := map[string]bool{}
	for index, action := range spec.Actions {
		if !viewActionAllowlist[action] {
			return fmt.Errorf("unknown custom view action %q", action)
		}
		if seenActions[action] {
			return errors.New("custom view actions must be unique")
		}
		seenActions[action] = true
		spec.Actions[index] = action
	}
	spec.Actions = cloneStrings(spec.Actions)
	for sectionIndex := range spec.Sections {
		section := &spec.Sections[sectionIndex]
		allowedColumns, ok := viewColumnAllowlist[section.Source]
		if !ok {
			return fmt.Errorf("unknown custom view source %q", section.Source)
		}
		if len(section.Title) > 256 {
			return errors.New("custom view section title is bounded")
		}
		if err := validateSectionFilters(section.Source, section.Filters); err != nil {
			return err
		}
		if section.Filters.Space != "" && section.Filters.Space != space {
			return errors.New("custom view cannot query outside its space")
		}
		if len(section.Columns) == 0 {
			section.Columns = cloneStrings(viewDefaultColumns[section.Source])
		}
		if len(section.Columns) > 16 {
			return errors.New("custom view columns are bounded to sixteen per section")
		}
		seenColumns := map[string]bool{}
		for _, column := range section.Columns {
			if column == "" || len(column) > 128 || !slices.Contains(allowedColumns, column) {
				return fmt.Errorf("unknown %s column %q", section.Source, column)
			}
			if seenColumns[column] {
				return fmt.Errorf("duplicate %s column %q", section.Source, column)
			}
			seenColumns[column] = true
		}
		section.Columns = cloneStrings(section.Columns)
		if section.Sort == "" {
			section.Sort = viewDefaultSort[section.Source]
		}
		sortColumn := strings.TrimPrefix(section.Sort, "-")
		if sortColumn == "" || !columnAllowed(section.Source, sortColumn) {
			return fmt.Errorf("unknown %s sort column %q", section.Source, section.Sort)
		}
		if section.Limit == 0 {
			section.Limit = 20
		}
		if section.Limit < 0 || section.Limit > 100 {
			return errors.New("custom view limit must be explicit and bounded to 100 rows")
		}
	}
	return nil
}

func legacyResultViewSpec(name, kind string) CustomViewSpec {
	return CustomViewSpec{
		Name: name,
		Sections: []ViewSectionSpec{{
			Source:  "results",
			Title:   "Results",
			Filters: ViewFilters{Kind: kind},
			Columns: cloneStrings(viewDefaultColumns["results"]),
			Sort:    "id",
			Limit:   100,
		}},
		Actions: []string{"inspect_result"},
	}
}

const viewColumns = `views.name,views.kind_filter,views.revision,views.title,views.description,views.spec_json,views.created_by,views.updated_by,views.updated_at`

func scanView(row interface{ Scan(...any) error }) (View, error) {
	var view View
	var specJSON string
	err := row.Scan(&view.Name, &view.KindFilter, &view.Revision, &view.Title, &view.Description, &specJSON, &view.CreatedBy, &view.UpdatedBy, &view.UpdatedAt)
	if err != nil {
		return view, err
	}
	if specJSON == "" {
		view.Spec = legacyResultViewSpec(view.Name, view.KindFilter)
	} else if err = json.Unmarshal([]byte(specJSON), &view.Spec); err != nil {
		return view, err
	}
	view.Spec.Sections = append([]ViewSectionSpec{}, view.Spec.Sections...)
	view.Spec.Actions = cloneStrings(view.Spec.Actions)
	for index := range view.Spec.Sections {
		view.Spec.Sections[index].Columns = cloneStrings(view.Spec.Sections[index].Columns)
	}
	return view, nil
}

func deriveViewKindFilter(spec CustomViewSpec) string {
	kind := ""
	for _, section := range spec.Sections {
		if section.Source == "results" && section.Filters.Kind != "" {
			if kind != "" && kind != section.Filters.Kind {
				return ""
			}
			kind = section.Filters.Kind
		}
	}
	return kind
}

func (s *Store) saveDeclarativeView(ctx context.Context, space, requestID, command, name string, spec CustomViewSpec, expectedRevision int64, updatedBy string, updatedAt int64, legacyFingerprint bool, legacyKind string) (View, error) {
	var view View
	if !validSpace(space) || requestID == "" || name == "" || len(name) > 128 || expectedRevision < 0 {
		return view, errors.New("invalid view")
	}
	if err := validateCustomViewSpec(space, name, &spec); err != nil {
		return view, err
	}
	updatedBy, _, updatedAt = provenanceDefaults(updatedBy, "", updatedAt)
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return view, err
	}
	var payload []byte
	if legacyFingerprint {
		payload, err = json.Marshal(struct {
			Name     string
			Kind     string
			Revision int64
		}{name, legacyKind, expectedRevision})
	} else {
		payload, err = json.Marshal(struct {
			Command  string
			Spec     string
			Revision int64
		}{command, string(specJSON), expectedRevision})
	}
	if err != nil {
		return view, err
	}
	digest := sha256Sum(payload)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return view, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return view, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, command, digest); err != nil {
		return view, err
	}
	var responseJSON string
	err = tx.QueryRowContext(ctx, `SELECT response_json FROM view_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&responseJSON)
	if err == nil && responseJSON != "" {
		if err = json.Unmarshal([]byte(responseJSON), &view); err != nil {
			return view, err
		}
		return view, tx.Commit()
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return view, err
	}
	var current int64
	var createdBy string
	err = tx.QueryRowContext(ctx, `SELECT revision,created_by FROM views WHERE space_id=? AND name=?`, spaceID, name).Scan(&current, &createdBy)
	if errors.Is(err, sql.ErrNoRows) {
		current = 0
		createdBy = updatedBy
	} else if err != nil {
		return view, err
	}
	if current != expectedRevision {
		return view, revisionConflict("view", expectedRevision, current)
	}
	kindFilter := deriveViewKindFilter(spec)
	view = View{Name: name, KindFilter: kindFilter, Revision: current + 1, Title: spec.Title, Description: spec.Description, Spec: spec, CreatedBy: createdBy, UpdatedBy: updatedBy, UpdatedAt: updatedAt}
	if _, err = tx.ExecContext(ctx, `INSERT INTO views(space_id,name,kind_filter,revision,title,description,spec_json,created_by,updated_by,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(space_id,name) DO UPDATE SET kind_filter=excluded.kind_filter,revision=excluded.revision,title=excluded.title,description=excluded.description,spec_json=excluded.spec_json,updated_by=excluded.updated_by,updated_at=excluded.updated_at`, spaceID, name, kindFilter, view.Revision, view.Title, view.Description, string(specJSON), createdBy, updatedBy, view.UpdatedAt); err != nil {
		return view, err
	}
	response, err := json.Marshal(view)
	if err != nil {
		return view, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO view_requests(space_id,request_id,name,kind_filter,revision,response_json) VALUES(?,?,?,?,?,?)`, spaceID, requestID, name, kindFilter, view.Revision, string(response)); err != nil {
		return view, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "view"); err != nil {
		return view, err
	}
	if err = tx.Commit(); err != nil {
		return view, err
	}
	return view, nil
}

func sha256Sum(payload []byte) string {
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}

func (s *Store) SaveView(ctx context.Context, space, requestID, name, kind string, expectedRevision int64) (View, error) {
	if kind != "" && !validKind(kind) {
		return View{}, errors.New("invalid view")
	}
	return s.saveDeclarativeView(ctx, space, requestID, "save-view", name, legacyResultViewSpec(name, kind), expectedRevision, "local-user", time.Now().UnixMilli(), true, kind)
}

func (s *Store) SaveCustomView(ctx context.Context, space, requestID, name string, raw json.RawMessage, expectedRevision int64, updatedBy string, updatedAt int64) (View, error) {
	var spec CustomViewSpec
	if len(raw) == 0 || len(raw) > 64*1024 || !json.Valid(raw) {
		return View{}, errors.New("custom view spec must be a bounded JSON object")
	}
	if err := jsonv2.Unmarshal(raw, &spec, jsonv2.RejectUnknownMembers(true)); err != nil {
		return View{}, err
	}
	return s.saveDeclarativeView(ctx, space, requestID, "save-custom-view", name, spec, expectedRevision, updatedBy, updatedAt, false, "")
}

func (s *Store) InspectView(ctx context.Context, space, name string) (View, error) {
	var view View
	view, err := scanView(s.db.QueryRowContext(ctx, `SELECT `+viewColumns+` FROM views JOIN spaces ON spaces.id=views.space_id WHERE spaces.name=? AND views.name=?`, space, name))
	if errors.Is(err, sql.ErrNoRows) {
		return view, errors.New("view not found")
	}
	return view, err
}

func (s *Store) ListViews(ctx context.Context, space string) ([]View, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+viewColumns+` FROM views JOIN spaces ON spaces.id=views.space_id WHERE spaces.name=? ORDER BY views.name`, space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	views := []View{}
	for rows.Next() {
		view, scanErr := scanView(rows)
		if scanErr != nil {
			return views, scanErr
		}
		views = append(views, view)
	}
	return views, rows.Err()
}

func (s *Store) OpenView(ctx context.Context, space, name string) (View, []Result, error) {
	var view View
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return view, nil, err
	}
	defer tx.Rollback()
	view, err = scanView(tx.QueryRowContext(ctx, `SELECT `+viewColumns+` FROM views JOIN spaces ON spaces.id=views.space_id WHERE spaces.name=? AND views.name=?`, space, name))
	if err != nil {
		return view, nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+resultColumns+` FROM results JOIN spaces ON spaces.id=results.space_id WHERE spaces.name=? AND (?='' OR results.kind=?) ORDER BY results.id LIMIT 101`, space, view.KindFilter, view.KindFilter)
	if err != nil {
		return view, nil, err
	}
	results := []Result{}
	totalBytes := 0
	for rows.Next() {
		var r Result
		if r, err = scanResult(rows); err != nil {
			rows.Close()
			return view, nil, err
		}
		totalBytes += len(r.Content) + len(r.Origin) + len(r.ArtifactHost) + len(r.ArtifactPath)
		if totalBytes > 2*1024*1024 {
			rows.Close()
			return view, nil, errors.New("view exceeds 2 MiB; narrow the filter")
		}
		results = append(results, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return view, nil, err
	}
	if err = rows.Close(); err != nil {
		return view, nil, err
	}
	if len(results) > 100 {
		return view, nil, errors.New("view exceeds 100 results; narrow the filter")
	}
	return view, results, tx.Commit()
}

func statesMatch(filter ViewFilters, state string) bool {
	states := filterValues(filter.State, filter.States)
	return len(states) == 0 || slices.Contains(states, state)
}

func taskViewRow(task WorkTask) map[string]any {
	writer := ""
	if task.Writer != nil {
		writer = task.Writer.Address
	}
	return map[string]any{
		"id": task.ID, "title": task.Title, "lifecycle": task.Lifecycle, "activity": task.Activity,
		"start_policy": task.StartPolicy, "parked": task.Parked, "backlog_since": task.BacklogSince,
		"started_at": task.StartedAt, "closed_at": task.ClosedAt, "closure_authority": task.ClosureAuthority,
		"closure_evidence": task.ClosureEvidence, "factory_repo": task.FactoryRepo, "factory_issue": task.FactoryIssue,
		"ready_decision": task.ReadyDecision, "held": task.Held, "blocked": task.Blocked, "group": task.Group,
		"writer": writer, "revision": task.Revision,
	}
}

func providerQuestionViewRow(q ProviderQuestion) map[string]any {
	return map[string]any{
		"question_id": q.QuestionID, "connection_id": q.ConnectionID, "account_epoch": q.AccountEpoch,
		"provider": q.Provider, "provider_request_id": q.ProviderRequestID, "provider_request_version": q.ProviderRequestVersion,
		"provider_action": q.ProviderAction, "originating_task_id": q.OriginatingTaskID, "originating_run_id": q.OriginatingRunID,
		"originating_step_id": q.OriginatingStepID, "state": q.State, "settled_choice": q.SettledChoice,
		"settled_by": q.SettledBy, "settled_at": q.SettledAt, "expires_at": q.ExpiresAt,
		"created_at": q.CreatedAt, "updated_at": q.UpdatedAt,
	}
}

func resultViewRow(result Result) map[string]any {
	return map[string]any{
		"id": result.ID, "kind": result.Kind, "content": result.Content, "origin": result.Origin,
		"artifact_host": result.ArtifactHost, "artifact_path": result.ArtifactPath, "revision": result.Revision,
		"evidence_class": result.EvidenceClass, "task_id": result.TaskID, "attempt_id": result.AttemptID,
		"work_intent_id": result.WorkIntentID, "checks": result.Checks, "source_refs": result.SourceRefs,
		"produced_by": result.ProducedBy, "produced_at": result.ProducedAt, "candidate_sha": result.CandidateSHA,
	}
}

func routineViewRow(routine Routine) map[string]any {
	return map[string]any{
		"routine_id": routine.RoutineID, "space": routine.Space, "name": routine.Name, "state": routine.State,
		"current_revision": routine.CurrentRevision, "next_fire_at": routine.NextFireAt, "last_planned_at": routine.LastPlannedAt,
		"paused_at": routine.PausedAt, "deleted_at": routine.DeletedAt, "created_at": routine.CreatedAt, "updated_at": routine.UpdatedAt,
	}
}

func compareViewValues(left, right any) int {
	if left == nil && right == nil {
		return 0
	}
	if left == nil {
		return -1
	}
	if right == nil {
		return 1
	}
	switch a := left.(type) {
	case int64:
		b, ok := right.(int64)
		if !ok {
			return strings.Compare(fmt.Sprint(left), fmt.Sprint(right))
		}
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	case string:
		b, ok := right.(string)
		if !ok {
			return strings.Compare(fmt.Sprint(left), fmt.Sprint(right))
		}
		return strings.Compare(a, b)
	case bool:
		b, ok := right.(bool)
		if !ok {
			return strings.Compare(fmt.Sprint(left), fmt.Sprint(right))
		}
		if a == b {
			return 0
		}
		if !a {
			return -1
		}
		return 1
	default:
		return strings.Compare(fmt.Sprint(left), fmt.Sprint(right))
	}
}

func compareViewRows(left, right map[string]any) int {
	keys := make([]string, 0, len(left)+len(right))
	seen := map[string]bool{}
	for key := range left {
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	for key := range right {
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		if comparison := compareViewValues(left[key], right[key]); comparison != 0 {
			return comparison
		}
	}
	return 0
}

func sortViewRows(rows []map[string]any, sortSpec, defaultKey string) {
	key := strings.TrimPrefix(sortSpec, "-")
	descending := strings.HasPrefix(sortSpec, "-")
	slices.SortStableFunc(rows, func(left, right map[string]any) int {
		comparison := compareViewValues(left[key], right[key])
		if descending {
			comparison = -comparison
		}
		if comparison != 0 {
			return comparison
		}
		if key != defaultKey {
			comparison = compareViewValues(left[defaultKey], right[defaultKey])
			if comparison != 0 {
				return comparison
			}
		}
		return compareViewRows(left, right)
	})
}

func projectViewRows(rows []map[string]any, source string, columns []string) []map[string]any {
	projected := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		item := make(map[string]any, len(columns)+len(viewActionIdentityColumns[source]))
		for _, column := range columns {
			item[column] = row[column]
		}
		for _, column := range viewActionIdentityColumns[source] {
			if value, ok := row[column]; ok {
				item[column] = value
			}
		}
		projected = append(projected, item)
	}
	return projected
}

func viewRowBytes(row map[string]any) int {
	total := 0
	for key, value := range row {
		total += len(key)
		switch typed := value.(type) {
		case string:
			total += len(typed)
		case []ResultCheck, []SourceRef:
			encoded, err := json.Marshal(typed)
			if err == nil {
				total += len(encoded)
			}
		default:
			total += 16
		}
	}
	return total
}

func filterTasks(rows []map[string]any, filters ViewFilters) []map[string]any {
	lifecycles := filterValues(filters.Lifecycle, filters.Lifecycles)
	filtered := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if len(lifecycles) != 0 && !slices.Contains(lifecycles, row["lifecycle"].(string)) {
			continue
		}
		if filters.Activity != "" && row["activity"].(string) != filters.Activity {
			continue
		}
		if filters.Group != "" && row["group"].(string) != filters.Group {
			continue
		}
		filtered = append(filtered, row)
	}
	return filtered
}

func filterDecisionRows(rows []map[string]any, filters ViewFilters) []map[string]any {
	filtered := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		state := row["state"].(string)
		if filters.PendingOnly && state != "pending" && state != "ready" {
			continue
		}
		if !statesMatch(filters, state) {
			continue
		}
		filtered = append(filtered, row)
	}
	return filtered
}

func filterResultRows(rows []map[string]any, filters ViewFilters) []map[string]any {
	filtered := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if filters.Kind != "" && row["kind"].(string) != filters.Kind {
			continue
		}
		if filters.EvidenceClass != "" && row["evidence_class"].(string) != filters.EvidenceClass {
			continue
		}
		if filters.TaskID != 0 && row["task_id"].(int64) != filters.TaskID {
			continue
		}
		if filters.LatestBrief && row["kind"].(string) != "markdown" {
			continue
		}
		filtered = append(filtered, row)
	}
	return filtered
}

func filterStateRows(rows []map[string]any, filters ViewFilters) []map[string]any {
	filtered := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		state := row["state"].(string)
		if filters.PendingOnly && state != "pending" {
			continue
		}
		if filters.TaskID != 0 {
			origin, ok := row["originating_task_id"].(int64)
			if !ok || origin != filters.TaskID {
				continue
			}
		}
		if !statesMatch(filters, state) {
			continue
		}
		filtered = append(filtered, row)
	}
	return filtered
}

func loadTaskViewRows(ctx context.Context, tx *sql.Tx, space string, now int64) ([]map[string]any, error) {
	rows, err := tx.QueryContext(ctx, `SELECT work_tasks.id FROM work_tasks JOIN spaces ON spaces.id=work_tasks.space_id WHERE spaces.name=? ORDER BY work_tasks.id`, space)
	if err != nil {
		return nil, err
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	result := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		task, err := readTask(ctx, tx, space, id, now)
		if err != nil {
			return nil, err
		}
		result = append(result, taskViewRow(task))
	}
	return result, nil
}

func loadDecisionViewRows(ctx context.Context, tx *sql.Tx, space string) ([]map[string]any, error) {
	result := []map[string]any{}
	rows, err := tx.QueryContext(ctx, `SELECT decisions.id,decisions.name,decisions.content,decisions.state,decisions.revision,decisions.target_revision FROM decisions JOIN spaces ON spaces.id=decisions.space_id WHERE spaces.name=? ORDER BY decisions.id`, space)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, revision, target int64
		var name, content, state string
		if err = rows.Scan(&id, &name, &content, &state, &revision, &target); err != nil {
			rows.Close()
			return nil, err
		}
		result = append(result, map[string]any{"id": fmt.Sprintf("memory:%d", id), "decision_id": id, "type": "memory", "task_id": int64(0), "name": name, "prompt": "", "content": content, "state": state, "revision": revision, "target_revision": target, "answer": ""})
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT work_decisions.id,work_decisions.task_id,work_decisions.prompt,work_decisions.state,work_decisions.revision,work_decisions.answer FROM work_decisions JOIN work_tasks ON work_tasks.id=work_decisions.task_id JOIN spaces ON spaces.id=work_tasks.space_id WHERE spaces.name=? ORDER BY work_decisions.id`, space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, taskID, revision int64
		var prompt, state, answer string
		if err = rows.Scan(&id, &taskID, &prompt, &state, &revision, &answer); err != nil {
			return nil, err
		}
		result = append(result, map[string]any{"id": fmt.Sprintf("task:%d", id), "decision_id": id, "type": "task", "task_id": taskID, "name": "", "prompt": prompt, "content": "", "state": state, "revision": revision, "target_revision": int64(0), "answer": answer})
	}
	return result, rows.Err()
}

func loadProviderQuestionViewRows(ctx context.Context, tx *sql.Tx, space string) ([]map[string]any, error) {
	var spaceID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE name=?`, space).Scan(&spaceID); err != nil {
		return nil, err
	}
	selectColumns := "provider_questions." + strings.ReplaceAll(questionColumns, ",", ",provider_questions.")
	rows, err := tx.QueryContext(ctx, `SELECT `+selectColumns+` FROM provider_questions
		LEFT JOIN work_tasks origin_tasks ON origin_tasks.id=provider_questions.originating_task_id
		LEFT JOIN routine_runs origin_runs ON origin_runs.run_id=provider_questions.originating_run_id
		LEFT JOIN work_tasks routine_tasks ON routine_tasks.id=origin_runs.task_id
		WHERE (provider_questions.originating_task_id<>0 AND origin_tasks.space_id=? AND (provider_questions.originating_run_id=0 OR routine_tasks.space_id=?))
		OR (provider_questions.originating_task_id=0 AND provider_questions.originating_run_id<>0 AND routine_tasks.space_id=?)
		ORDER BY provider_questions.created_at,provider_questions.question_id`, spaceID, spaceID, spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []map[string]any{}
	for rows.Next() {
		question, scanErr := scanQuestion(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, providerQuestionViewRow(question))
	}
	return result, rows.Err()
}

func loadResultViewRows(ctx context.Context, tx *sql.Tx, space string) ([]map[string]any, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+resultColumns+` FROM results JOIN spaces ON spaces.id=results.space_id WHERE spaces.name=? ORDER BY results.id`, space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []map[string]any{}
	for rows.Next() {
		item, scanErr := scanResult(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, resultViewRow(item))
	}
	return result, rows.Err()
}

func loadRoutineViewRows(ctx context.Context, tx *sql.Tx, space string) ([]map[string]any, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+routineColumns+` FROM `+routineFrom+` WHERE spaces.name=? ORDER BY routines.created_at,routines.routine_id`, space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []map[string]any{}
	for rows.Next() {
		routine, scanErr := scanRoutine(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		result = append(result, routineViewRow(routine))
	}
	return result, rows.Err()
}

func evaluateViewSection(ctx context.Context, tx *sql.Tx, space string, now int64, section ViewSectionSpec) (ViewSectionResult, error) {
	var rows []map[string]any
	var err error
	switch section.Source {
	case "tasks":
		rows, err = loadTaskViewRows(ctx, tx, space, now)
		if err == nil {
			rows = filterTasks(rows, section.Filters)
		}
	case "decisions":
		rows, err = loadDecisionViewRows(ctx, tx, space)
		if err == nil {
			rows = filterDecisionRows(rows, section.Filters)
		}
	case "provider_questions":
		rows, err = loadProviderQuestionViewRows(ctx, tx, space)
		if err == nil {
			rows = filterStateRows(rows, section.Filters)
		}
	case "results":
		rows, err = loadResultViewRows(ctx, tx, space)
		if err == nil {
			rows = filterResultRows(rows, section.Filters)
		}
	case "routines":
		rows, err = loadRoutineViewRows(ctx, tx, space)
		if err == nil {
			rows = filterStateRows(rows, section.Filters)
		}
	default:
		err = fmt.Errorf("unknown custom view source %q", section.Source)
	}
	if err != nil {
		return ViewSectionResult{}, err
	}
	sortSpec := section.Sort
	limit := section.Limit
	if section.Source == "results" && section.Filters.LatestBrief {
		sortSpec = "-id"
		limit = 1
	}
	sortViewRows(rows, sortSpec, viewDefaultSort[section.Source])
	if int64(len(rows)) > limit {
		rows = rows[:limit]
	}
	projected := projectViewRows(rows, section.Source, section.Columns)
	total := 0
	for _, row := range projected {
		total += viewRowBytes(row)
		if total > 2*1024*1024 {
			return ViewSectionResult{}, errors.New("view evaluation exceeds 2 MiB; narrow the query")
		}
	}
	return ViewSectionResult{Source: section.Source, Title: section.Title, Columns: cloneStrings(section.Columns), Rows: projected}, nil
}

func (s *Store) EvaluateView(ctx context.Context, space, name string, now int64) (ViewEvaluation, error) {
	evaluation := ViewEvaluation{Sections: []ViewSectionResult{}}
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return evaluation, err
	}
	defer tx.Rollback()
	view, err := scanView(tx.QueryRowContext(ctx, `SELECT `+viewColumns+` FROM views JOIN spaces ON spaces.id=views.space_id WHERE spaces.name=? AND views.name=?`, space, name))
	if errors.Is(err, sql.ErrNoRows) {
		return evaluation, errors.New("view not found")
	}
	if err != nil {
		return evaluation, err
	}
	if err = validateViewSpace(space, view.Spec); err != nil {
		return evaluation, err
	}
	evaluation.View = view
	totalBytes := 0
	for _, section := range view.Spec.Sections {
		result, sectionErr := evaluateViewSection(ctx, tx, space, now, section)
		if sectionErr != nil {
			return evaluation, sectionErr
		}
		for _, row := range result.Rows {
			totalBytes += viewRowBytes(row)
		}
		if totalBytes > 2*1024*1024 {
			return evaluation, errors.New("view evaluation exceeds 2 MiB; narrow the query")
		}
		evaluation.Sections = append(evaluation.Sections, result)
	}
	if err = tx.Commit(); err != nil {
		return evaluation, err
	}
	return evaluation, nil
}
