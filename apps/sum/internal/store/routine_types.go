package store

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	RoutineDraft   = "draft"
	RoutineEnabled = "enabled"
	RoutinePaused  = "paused"
	RoutineDeleted = "deleted"

	RoutineScheduleOnce     = "once"
	RoutineScheduleInterval = "interval"
	RoutineScheduleDaily    = "daily"
	RoutineScheduleWeekdays = "weekdays"
	RoutineScheduleEvent    = "event"

	RoutineTriggerSchedule = "schedule"
	RoutineTriggerManual   = "manual"
	RoutineTriggerEvent    = "event"

	RoutineOccurrencePending         = "pending"
	RoutineOccurrenceCoalesced       = "coalesced"
	RoutineOccurrenceAdmitted        = "admitted"
	RoutineOccurrenceCompleted       = "completed"
	RoutineOccurrenceFailed          = "failed"
	RoutineOccurrenceWaitingQuestion = "waiting_question"
	RoutineOccurrenceCancelled       = "cancelled"
	RoutineOccurrenceSkipped         = "skipped"

	RoutineDeliveryPending   = "pending"
	RoutineDeliveryDelivered = "delivered"
	RoutineDeliveryFailed    = "failed"

	RoutineRunRunning         = "running"
	RoutineRunWaitingQuestion = "waiting_question"
	RoutineRunWaitingRecovery = "waiting_recovery"
	RoutineRunCompleted       = "completed"
	RoutineRunFailed          = "failed"
	RoutineRunCancelled       = "cancelled"

	RoutineStepPending         = "pending"
	RoutineStepCompleted       = "completed"
	RoutineStepWaitingQuestion = "waiting_question"
	RoutineStepUncertain       = "uncertain"
	RoutineStepFailed          = "failed"

	RoutineStepGatewayCall      = "gateway_call"
	RoutineStepEngineSynthesize = "engine_synthesize"
	RoutineStepFormat           = "format"
)

var ErrRoutineBindingInvalid = errors.New("routine connection binding is not current")

type RoutineScheduleSpec struct {
	Timezone        string   `json:"timezone"`
	Weekdays        []string `json:"weekdays"`
	Hour            int64    `json:"hour"`
	Minute          int64    `json:"minute"`
	IntervalSeconds int64    `json:"interval_seconds"`
	OnceAt          int64    `json:"once_at"`
	AnchorAt        int64    `json:"anchor_at"`
}

type RoutineStepSpec struct {
	StepID       string         `json:"step_id"`
	Kind         string         `json:"kind"`
	ConnectionID string         `json:"connection_id,omitempty"`
	ActionID     string         `json:"action_id,omitempty"`
	Input        jsontext.Value `json:"input,omitempty"`
	Template     string         `json:"template,omitempty"`
}

type RoutineConnectionBinding struct {
	ConnectionID string      `json:"connection_id"`
	AccountEpoch string      `json:"account_epoch"`
	ActionID     string      `json:"action_id"`
	TargetScope  TargetScope `json:"target_scope"`
	GrantID      string      `json:"grant_id"`
}

type RoutineSpendPolicy struct {
	Route          string `json:"route"`
	PaidFallback   string `json:"paid_fallback"`
	MaxEngineSteps int64  `json:"max_engine_steps"`
	MaxOutputBytes int64  `json:"max_output_bytes"`
}

type RoutineSpec struct {
	Name                 string                     `json:"name"`
	ScheduleKind         string                     `json:"schedule_kind"`
	Schedule             RoutineScheduleSpec        `json:"schedule"`
	OriginatingAuthority string                     `json:"originating_authority"`
	CreatedBy            string                     `json:"created_by"`
	SourceProject        string                     `json:"source_project,omitempty"`
	Cwd                  string                     `json:"cwd,omitempty"`
	Prompt               string                     `json:"prompt"`
	Steps                []RoutineStepSpec          `json:"steps"`
	PermittedConnections []RoutineConnectionBinding `json:"permitted_connections"`
	SpendPolicy          RoutineSpendPolicy         `json:"spend_policy"`
}

type Routine struct {
	RoutineID       string `json:"routine_id"`
	Space           string `json:"space"`
	Name            string `json:"name"`
	State           string `json:"state"`
	CurrentRevision int64  `json:"current_revision"`
	NextFireAt      int64  `json:"next_fire_at,omitempty"`
	LastPlannedAt   int64  `json:"last_planned_at,omitempty"`
	PausedAt        int64  `json:"paused_at,omitempty"`
	DeletedAt       int64  `json:"deleted_at,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

type RoutineRevision struct {
	RoutineID            string                     `json:"routine_id"`
	Revision             int64                      `json:"revision"`
	ScheduleKind         string                     `json:"schedule_kind"`
	Schedule             RoutineScheduleSpec        `json:"schedule"`
	OriginatingAuthority string                     `json:"originating_authority"`
	CreatedBy            string                     `json:"created_by"`
	SourceProject        string                     `json:"source_project,omitempty"`
	Cwd                  string                     `json:"cwd,omitempty"`
	Prompt               string                     `json:"prompt"`
	Steps                []RoutineStepSpec          `json:"steps"`
	PermittedConnections []RoutineConnectionBinding `json:"permitted_connections"`
	SpendPolicy          RoutineSpendPolicy         `json:"spend_policy"`
	CreatedAt            int64                      `json:"created_at"`
}

type RoutineFirePreview struct {
	AtUTC   int64  `json:"at_utc"`
	UTC     string `json:"utc"`
	Local   string `json:"local"`
	Weekday string `json:"weekday"`
}

type RoutineOccurrence struct {
	OccurrenceID    string `json:"occurrence_id"`
	RoutineID       string `json:"routine_id"`
	Revision        int64  `json:"revision"`
	TriggerKind     string `json:"trigger_kind"`
	PlannedAt       int64  `json:"planned_at"`
	MissedCount     int64  `json:"missed_count"`
	CoalescedCount  int64  `json:"coalesced_count"`
	State           string `json:"state"`
	DeliveryState   string `json:"delivery_state"`
	DeliveryAt      int64  `json:"delivery_at,omitempty"`
	TaskID          int64  `json:"task_id,omitempty"`
	RunID           int64  `json:"run_id,omitempty"`
	ResultID        int64  `json:"result_id,omitempty"`
	ManualRequestID string `json:"manual_request_id,omitempty"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

type RoutineDelivery struct {
	DeliveryID   string `json:"delivery_id"`
	OccurrenceID string `json:"occurrence_id"`
	RoutineID    string `json:"routine_id"`
	Space        string `json:"space"`
	State        string `json:"state"`
	Attempts     int64  `json:"attempts"`
	LastError    string `json:"last_error,omitempty"`
	DeliveredAt  int64  `json:"delivered_at,omitempty"`
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

type RoutineRun struct {
	RunID             int64  `json:"run_id"`
	OccurrenceID      string `json:"occurrence_id"`
	RoutineID         string `json:"routine_id"`
	Revision          int64  `json:"revision"`
	TaskID            int64  `json:"task_id"`
	State             string `json:"state"`
	CurrentStepIndex  int64  `json:"current_step_index"`
	PendingQuestionID string `json:"pending_question_id,omitempty"`
	ResultID          int64  `json:"result_id,omitempty"`
	ErrorText         string `json:"error_text,omitempty"`
	StartedAt         int64  `json:"started_at"`
	FinishedAt        int64  `json:"finished_at,omitempty"`
}

type RoutineStep struct {
	RunID          int64          `json:"run_id"`
	StepIndex      int64          `json:"step_index"`
	StepID         string         `json:"step_id"`
	Kind           string         `json:"kind"`
	State          string         `json:"state"`
	ActionCallID   string         `json:"action_call_id,omitempty"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
	Output         jsontext.Value `json:"output"`
	Receipt        jsontext.Value `json:"receipt"`
	ErrorText      string         `json:"error_text,omitempty"`
	DispatchedAt   int64          `json:"dispatched_at,omitempty"`
	CreatedAt      int64          `json:"created_at"`
	UpdatedAt      int64          `json:"updated_at"`
}

type RoutineRunDetail struct {
	Run        RoutineRun        `json:"run"`
	Routine    Routine           `json:"routine"`
	Revision   RoutineRevision   `json:"revision"`
	Occurrence RoutineOccurrence `json:"occurrence"`
	Steps      []RoutineStep     `json:"steps"`
}

func normalizeRoutineSpec(spec RoutineSpec, now int64) RoutineSpec {
	spec.Name = strings.TrimSpace(spec.Name)
	spec.OriginatingAuthority = strings.TrimSpace(spec.OriginatingAuthority)
	spec.CreatedBy = strings.TrimSpace(spec.CreatedBy)
	spec.Steps = append([]RoutineStepSpec{}, spec.Steps...)
	spec.PermittedConnections = append([]RoutineConnectionBinding{}, spec.PermittedConnections...)
	spec.Schedule.Weekdays = append([]string{}, spec.Schedule.Weekdays...)
	if spec.ScheduleKind == RoutineScheduleInterval && spec.Schedule.AnchorAt == 0 {
		spec.Schedule.AnchorAt = now
	}
	if spec.SpendPolicy.Route == "" {
		spec.SpendPolicy.Route = "included-allowance"
	}
	if spec.SpendPolicy.PaidFallback == "" {
		spec.SpendPolicy.PaidFallback = "denied"
	}
	if spec.SpendPolicy.MaxOutputBytes == 0 {
		spec.SpendPolicy.MaxOutputBytes = 64 * 1024
	}
	return spec
}

func validRoutineAction(actionID string) bool {
	switch actionID {
	case "google.drive.search", "google.docs.read", "notion.search", "notion.read_page", "notion.update_page", "notion.append_brief":
		return true
	default:
		return false
	}
}

func validateRoutineSpec(spec RoutineSpec) error {
	if spec.Name == "" || len(spec.Name) > 128 || strings.ContainsAny(spec.Name, "\x00\r\n") {
		return errors.New("routine name is required and must be bounded single-line text")
	}
	if spec.OriginatingAuthority == "" || len(spec.OriginatingAuthority) > 256 || strings.ContainsAny(spec.OriginatingAuthority, "\x00\r\n") || spec.CreatedBy == "" || len(spec.CreatedBy) > 256 || strings.ContainsAny(spec.CreatedBy, "\x00\r\n") {
		return errors.New("routine requires bounded single-line originating authority and creator")
	}
	if len(spec.Prompt) > 64*1024 || len(spec.SourceProject) > 256 || len(spec.Cwd) > 4096 {
		return errors.New("routine prompt, project, and cwd exceed their bounds")
	}
	switch spec.ScheduleKind {
	case RoutineScheduleOnce, RoutineScheduleInterval, RoutineScheduleDaily, RoutineScheduleWeekdays, RoutineScheduleEvent:
	default:
		return errors.New("routine schedule kind must be once, interval, daily, weekdays, or event")
	}
	if spec.ScheduleKind == RoutineScheduleEvent {
		return errors.New("event routines are reserved for the next slice and cannot be saved yet")
	}
	if spec.Schedule.Timezone == "" || len(spec.Schedule.Timezone) > 128 {
		return errors.New("routine schedule requires a bounded explicit IANA timezone")
	}
	if _, err := time.LoadLocation(spec.Schedule.Timezone); err != nil {
		return errors.New("routine schedule timezone is not a valid IANA location")
	}
	if spec.Schedule.Weekdays == nil {
		return errors.New("routine schedule weekdays must be an explicit JSON slice")
	}
	if len(spec.Schedule.Weekdays) > 7 {
		return errors.New("routine weekdays are limited to the seven distinct weekday names")
	}
	seenWeekdays := map[string]bool{}
	for _, weekday := range spec.Schedule.Weekdays {
		switch weekday {
		case "mon", "tue", "wed", "thu", "fri", "sat", "sun":
		default:
			return errors.New("routine weekdays use mon, tue, wed, thu, fri, sat, or sun")
		}
		if seenWeekdays[weekday] {
			return errors.New("routine weekdays must be distinct")
		}
		seenWeekdays[weekday] = true
	}
	switch spec.ScheduleKind {
	case RoutineScheduleOnce:
		if spec.Schedule.OnceAt <= 0 {
			return errors.New("once schedule requires a positive Unix millisecond instant")
		}
	case RoutineScheduleInterval:
		if spec.Schedule.IntervalSeconds <= 0 || spec.Schedule.IntervalSeconds > 7*24*60*60 {
			return errors.New("interval schedule requires an interval between one second and one week")
		}
	case RoutineScheduleDaily, RoutineScheduleWeekdays:
		if spec.Schedule.Hour < 0 || spec.Schedule.Hour > 23 || spec.Schedule.Minute < 0 || spec.Schedule.Minute > 59 {
			return errors.New("daily and weekday schedules require hour 0-23 and minute 0-59")
		}
		if spec.ScheduleKind == RoutineScheduleWeekdays && len(spec.Schedule.Weekdays) == 0 {
			return errors.New("weekdays schedule requires at least one selected weekday")
		}
	}
	if spec.Steps == nil || len(spec.Steps) == 0 || len(spec.Steps) > 32 {
		return errors.New("routine steps must be an explicit bounded non-empty JSON slice")
	}
	if spec.PermittedConnections == nil || len(spec.PermittedConnections) > 32 {
		return errors.New("routine permitted connections must be an explicit bounded JSON slice")
	}
	seenSteps := map[string]bool{}
	engineSteps := int64(0)
	for index, step := range spec.Steps {
		if step.StepID == "" || len(step.StepID) > 64 || strings.ContainsAny(step.StepID, ".\x00\r\n\t ") {
			return fmt.Errorf("routine step %d requires a bounded dot-free step_id", index)
		}
		if seenSteps[step.StepID] {
			return errors.New("routine step IDs must be unique")
		}
		seenSteps[step.StepID] = true
		switch step.Kind {
		case RoutineStepGatewayCall:
			if step.ConnectionID == "" || len(step.ConnectionID) > 128 || !validRoutineAction(step.ActionID) || len(step.Input) == 0 || len(step.Input) > 64*1024 || !step.Input.IsValid() {
				return errors.New("gateway routine steps require a bounded connection, typed action, and valid JSON input")
			}
			var inputObject map[string]any
			if err := json.Unmarshal(step.Input, &inputObject); err != nil || inputObject == nil {
				return errors.New("gateway routine step input must be a JSON object")
			}
		case RoutineStepEngineSynthesize:
			engineSteps++
			if strings.TrimSpace(step.Template) == "" || len(step.Template) > 32*1024 {
				return errors.New("engine synthesis steps require a bounded prompt template")
			}
		case RoutineStepFormat:
			if strings.TrimSpace(step.Template) == "" || len(step.Template) > 64*1024 {
				return errors.New("format steps require a bounded template")
			}
		default:
			return errors.New("routine step kind must be gateway_call, engine_synthesize, or format")
		}
	}
	seenBindings := map[string]bool{}
	for _, binding := range spec.PermittedConnections {
		if binding.ConnectionID == "" || len(binding.ConnectionID) > 128 || binding.AccountEpoch == "" || len(binding.AccountEpoch) > 128 || binding.GrantID == "" || len(binding.GrantID) > 128 || !validRoutineAction(binding.ActionID) {
			return errors.New("routine connection bindings require bounded exact connection, account epoch, action, and grant IDs")
		}
		if ScopeEmpty(binding.TargetScope) {
			return errors.New("routine connection bindings require a concrete target scope")
		}
		if err := ValidateTargetScope("", binding.TargetScope); err != nil {
			return errors.New("routine connection binding target scope is unsafe")
		}
		bindingKey := binding.ConnectionID + "\x00" + binding.ActionID
		if seenBindings[bindingKey] {
			return errors.New("routine connection bindings must not duplicate a connection and action")
		}
		seenBindings[bindingKey] = true
	}
	for _, step := range spec.Steps {
		if step.Kind != RoutineStepGatewayCall {
			continue
		}
		matched := false
		for _, binding := range spec.PermittedConnections {
			if binding.ConnectionID == step.ConnectionID && binding.ActionID == step.ActionID {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("gateway step %s lacks an exact permitted connection binding", step.StepID)
		}
	}
	if spec.SpendPolicy.PaidFallback != "denied" {
		return errors.New("routine spend policy must deny paid fallback")
	}
	if spec.SpendPolicy.Route != "included-allowance" && spec.SpendPolicy.Route != "none" {
		return errors.New("routine spend policy route must be included-allowance or none")
	}
	if spec.SpendPolicy.MaxEngineSteps < 0 || spec.SpendPolicy.MaxEngineSteps > 32 || spec.SpendPolicy.MaxEngineSteps < engineSteps {
		return errors.New("routine spend policy does not cover its bounded engine synthesis steps")
	}
	if engineSteps > 0 && spec.SpendPolicy.Route != "included-allowance" {
		return errors.New("engine synthesis requires the included-allowance route")
	}
	if spec.SpendPolicy.MaxOutputBytes <= 0 || spec.SpendPolicy.MaxOutputBytes > 256*1024 {
		return errors.New("routine spend policy requires a bounded positive output limit")
	}
	return nil
}

func scanRoutine(row interface{ Scan(...any) error }) (Routine, error) {
	var routine Routine
	err := row.Scan(&routine.RoutineID, &routine.Space, &routine.Name, &routine.State, &routine.CurrentRevision, &routine.NextFireAt, &routine.LastPlannedAt, &routine.PausedAt, &routine.DeletedAt, &routine.CreatedAt, &routine.UpdatedAt)
	return routine, err
}

const routineColumns = `routines.routine_id,spaces.name,routines.name,routines.state,routines.current_revision,routines.next_fire_at,routines.last_planned_at,routines.paused_at,routines.deleted_at,routines.created_at,routines.updated_at`
const routineFrom = `routines JOIN spaces ON spaces.id=routines.space_id`

func scanRoutineRevision(row interface{ Scan(...any) error }) (RoutineRevision, error) {
	var revision RoutineRevision
	var schedule, steps, bindings, spend string
	err := row.Scan(&revision.RoutineID, &revision.Revision, &revision.ScheduleKind, &schedule, &revision.OriginatingAuthority, &revision.CreatedBy, &revision.SourceProject, &revision.Cwd, &revision.Prompt, &steps, &bindings, &spend, &revision.CreatedAt)
	if err != nil {
		return revision, err
	}
	revision.Schedule.Weekdays = []string{}
	revision.Steps = []RoutineStepSpec{}
	revision.PermittedConnections = []RoutineConnectionBinding{}
	if err = json.Unmarshal([]byte(schedule), &revision.Schedule); err != nil {
		return revision, err
	}
	if err = json.Unmarshal([]byte(steps), &revision.Steps); err != nil {
		return revision, err
	}
	if err = json.Unmarshal([]byte(bindings), &revision.PermittedConnections); err != nil {
		return revision, err
	}
	if err = json.Unmarshal([]byte(spend), &revision.SpendPolicy); err != nil {
		return revision, err
	}
	revision.Schedule.Weekdays = append([]string{}, revision.Schedule.Weekdays...)
	revision.Steps = append([]RoutineStepSpec{}, revision.Steps...)
	revision.PermittedConnections = append([]RoutineConnectionBinding{}, revision.PermittedConnections...)
	return revision, nil
}

const routineRevisionColumns = `routine_id,revision,schedule_kind,schedule_spec_json,originating_authority,created_by,source_project,cwd,prompt,steps_json,permitted_connections_json,spend_policy_json,created_at`
const routineRevisionColumnsPrefixed = `routine_revisions.routine_id,routine_revisions.revision,routine_revisions.schedule_kind,routine_revisions.schedule_spec_json,routine_revisions.originating_authority,routine_revisions.created_by,routine_revisions.source_project,routine_revisions.cwd,routine_revisions.prompt,routine_revisions.steps_json,routine_revisions.permitted_connections_json,routine_revisions.spend_policy_json,routine_revisions.created_at`

func scanRoutineOccurrence(row interface{ Scan(...any) error }) (RoutineOccurrence, error) {
	var occurrence RoutineOccurrence
	err := row.Scan(&occurrence.OccurrenceID, &occurrence.RoutineID, &occurrence.Revision, &occurrence.TriggerKind, &occurrence.PlannedAt, &occurrence.MissedCount, &occurrence.CoalescedCount, &occurrence.State, &occurrence.DeliveryState, &occurrence.DeliveryAt, &occurrence.TaskID, &occurrence.RunID, &occurrence.ResultID, &occurrence.ManualRequestID, &occurrence.CreatedAt, &occurrence.UpdatedAt)
	return occurrence, err
}

const routineOccurrenceColumns = `occurrence_id,routine_id,revision,trigger_kind,planned_at,missed_count,coalesced_count,state,delivery_state,delivery_at,task_id,run_id,result_id,manual_request_id,created_at,updated_at`

func scanRoutineDelivery(row interface{ Scan(...any) error }) (RoutineDelivery, error) {
	var delivery RoutineDelivery
	err := row.Scan(&delivery.DeliveryID, &delivery.OccurrenceID, &delivery.RoutineID, &delivery.Space, &delivery.State, &delivery.Attempts, &delivery.LastError, &delivery.DeliveredAt, &delivery.CreatedAt, &delivery.UpdatedAt)
	return delivery, err
}

const routineDeliveryColumns = `routine_deliveries.delivery_id,routine_deliveries.occurrence_id,routine_deliveries.routine_id,spaces.name,routine_deliveries.state,routine_deliveries.attempts,routine_deliveries.last_error,routine_deliveries.delivered_at,routine_deliveries.created_at,routine_deliveries.updated_at`

func scanRoutineRun(row interface{ Scan(...any) error }) (RoutineRun, error) {
	var run RoutineRun
	err := row.Scan(&run.RunID, &run.OccurrenceID, &run.RoutineID, &run.Revision, &run.TaskID, &run.State, &run.CurrentStepIndex, &run.PendingQuestionID, &run.ResultID, &run.ErrorText, &run.StartedAt, &run.FinishedAt)
	return run, err
}

const routineRunColumns = `run_id,occurrence_id,routine_id,revision,task_id,state,current_step_index,pending_question_id,result_id,error_text,started_at,finished_at`

func scanRoutineStep(row interface{ Scan(...any) error }) (RoutineStep, error) {
	var step RoutineStep
	var output, receipt string
	err := row.Scan(&step.RunID, &step.StepIndex, &step.StepID, &step.Kind, &step.State, &step.ActionCallID, &step.IdempotencyKey, &output, &receipt, &step.ErrorText, &step.DispatchedAt, &step.CreatedAt, &step.UpdatedAt)
	if err != nil {
		return step, err
	}
	step.Output = jsontext.Value(output)
	step.Receipt = jsontext.Value(receipt)
	return step, nil
}

const routineStepColumns = `run_id,step_index,step_id,kind,state,action_call_id,idempotency_key,output_json,receipt_json,error_text,dispatched_at,created_at,updated_at`

func routineSpecJSON(spec RoutineSpec) (schedule, steps, bindings, spend string, err error) {
	var encoded []byte
	if encoded, err = json.Marshal(spec.Schedule); err != nil {
		return "", "", "", "", err
	}
	schedule = string(encoded)
	if encoded, err = json.Marshal(append([]RoutineStepSpec{}, spec.Steps...)); err != nil {
		return "", "", "", "", err
	}
	steps = string(encoded)
	if encoded, err = json.Marshal(append([]RoutineConnectionBinding{}, spec.PermittedConnections...)); err != nil {
		return "", "", "", "", err
	}
	bindings = string(encoded)
	if encoded, err = json.Marshal(spec.SpendPolicy); err != nil {
		return "", "", "", "", err
	}
	spend = string(encoded)
	return schedule, steps, bindings, spend, nil
}

func activeRoutineRunState(state string) bool {
	return slices.Contains([]string{RoutineRunRunning, RoutineRunWaitingQuestion, RoutineRunWaitingRecovery}, state)
}

func scanOptionalRoutineRevision(ctx context.Context, tx *sql.Tx, routineID string, revision int64) (RoutineRevision, error) {
	return scanRoutineRevision(tx.QueryRowContext(ctx, `SELECT `+routineRevisionColumns+` FROM routine_revisions WHERE routine_id=? AND revision=?`, routineID, revision))
}
