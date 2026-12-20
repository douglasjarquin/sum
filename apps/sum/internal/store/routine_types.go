package store

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"path/filepath"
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

	RoutineEventSourceGitHubCIFailure = "github.ci.failure"

	RoutineRecoveryTransport       = "transport"
	RoutineRecoveryRateLimit       = "rate_limit"
	RoutineRecoveryQuotaWait       = "quota_wait"
	RoutineRecoveryAdmissionWait   = "admission_wait"
	RoutineRecoveryAuthFailure     = "auth_failure"
	RoutineRecoverySettlementProof = "settlement_proof"

	RoutineScreeningPassNoCondition = "pass_no_condition"
	RoutineScreeningPassRequired    = "pass_required"
	RoutineScreeningPassEvent       = "pass_event"
	RoutineScreeningPassUnavailable = "pass_jev_unavailable"
	RoutineScreeningPassAbstained   = "pass_jev_abstained"
	RoutineScreeningPassError       = "pass_jev_error"
	RoutineScreeningSuppress        = "suppress_optional_event"
	RoutineScreeningBaseline        = "baseline_skipped"
)

const (
	RoutineEventMinPollSeconds int64 = 30
	RoutineEventMaxPollSeconds int64 = 3600
)

var (
	ErrRoutineBindingInvalid         = errors.New("routine connection binding is not current")
	ErrRoutineBindingAuthUnavailable = errors.New("routine connection binding is waiting for credential availability")
)

type RoutineScheduleSpec struct {
	Timezone        string   `json:"timezone"`
	Weekdays        []string `json:"weekdays"`
	Hour            int64    `json:"hour"`
	Minute          int64    `json:"minute"`
	IntervalSeconds int64    `json:"interval_seconds"`
	OnceAt          int64    `json:"once_at"`
	AnchorAt        int64    `json:"anchor_at"`
}

type RoutineEventTrigger struct {
	Source              string   `json:"source"`
	ConnectionID        string   `json:"connection_id"`
	AccountEpoch        string   `json:"account_epoch"`
	GrantID             string   `json:"grant_id"`
	Owner               string   `json:"owner"`
	Repo                string   `json:"repo"`
	Workflow            string   `json:"workflow,omitempty"`
	Branch              string   `json:"branch,omitempty"`
	PollSeconds         int64    `json:"poll_seconds"`
	Required            bool     `json:"required"`
	RelevanceCondition  string   `json:"relevance_condition,omitempty"`
	RequiredObligations []string `json:"required_obligations"`
}

func (t RoutineEventTrigger) EventKey(runID, runAttempt int64) string {
	return "github.ci.failure:" + t.Owner + "/" + t.Repo + ":" + fmt.Sprint(runID) + ":" + fmt.Sprint(runAttempt)
}

func (t RoutineEventTrigger) sameTarget(other RoutineEventTrigger) bool {
	return t.Source == other.Source && t.ConnectionID == other.ConnectionID && t.AccountEpoch == other.AccountEpoch && t.Owner == other.Owner && t.Repo == other.Repo && t.Workflow == other.Workflow && t.Branch == other.Branch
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
	Route                 string   `json:"route"`
	PaidFallback          string   `json:"paid_fallback"`
	MaxEngineSteps        int64    `json:"max_engine_steps"`
	MaxOutputBytes        int64    `json:"max_output_bytes"`
	AdmissionRole         string   `json:"admission_role,omitempty"`
	AdmissionPolicyPath   string   `json:"admission_policy_path,omitempty"`
	AdmissionCoordination string   `json:"admission_coordination,omitempty"`
	AdmissionPreference   string   `json:"admission_preference,omitempty"`
	AdmissionRequire      []string `json:"admission_require,omitempty"`
}

type RoutineSpec struct {
	Name                 string                     `json:"name"`
	ScheduleKind         string                     `json:"schedule_kind"`
	Schedule             RoutineScheduleSpec        `json:"schedule"`
	EventTrigger         *RoutineEventTrigger       `json:"event_trigger,omitempty"`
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
	EventTrigger         *RoutineEventTrigger       `json:"event_trigger,omitempty"`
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
	EventKey        string `json:"event_key,omitempty"`
	EventJSON       string `json:"event_json,omitempty"`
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
	RecoveryClass     string `json:"recovery_class,omitempty"`
	RetryAfterAt      int64  `json:"retry_after_at,omitempty"`
	RecoveryAttempts  int64  `json:"recovery_attempts,omitempty"`
	RecoveryReason    string `json:"recovery_reason,omitempty"`
}

type RoutineStep struct {
	RunID                int64          `json:"run_id"`
	StepIndex            int64          `json:"step_index"`
	StepID               string         `json:"step_id"`
	Kind                 string         `json:"kind"`
	State                string         `json:"state"`
	ActionCallID         string         `json:"action_call_id,omitempty"`
	IdempotencyKey       string         `json:"idempotency_key,omitempty"`
	SettlementQuestionID string         `json:"settlement_question_id,omitempty"`
	Output               jsontext.Value `json:"output"`
	Receipt              jsontext.Value `json:"receipt"`
	ErrorText            string         `json:"error_text,omitempty"`
	DispatchedAt         int64          `json:"dispatched_at,omitempty"`
	CreatedAt            int64          `json:"created_at"`
	UpdatedAt            int64          `json:"updated_at"`
}

type RoutineRunDetail struct {
	Run        RoutineRun        `json:"run"`
	Routine    Routine           `json:"routine"`
	Revision   RoutineRevision   `json:"revision"`
	Occurrence RoutineOccurrence `json:"occurrence"`
	Steps      []RoutineStep     `json:"steps"`
}

type RoutineEventCursor struct {
	RoutineID           string `json:"routine_id"`
	Source              string `json:"source"`
	ConnectionID        string `json:"connection_id"`
	AccountEpoch        string `json:"account_epoch"`
	Owner               string `json:"owner"`
	Repo                string `json:"repo"`
	Cursor              string `json:"cursor"`
	BaselineEstablished bool   `json:"baseline_established"`
	CursorGeneration    int64  `json:"cursor_generation"`
	CursorUpdatedAt     int64  `json:"cursor_updated_at,omitempty"`
	LastPollAt          int64  `json:"last_poll_at,omitempty"`
	NextPollAt          int64  `json:"next_poll_at,omitempty"`
	RetainedWindow      int64  `json:"retained_window,omitempty"`
	ScanFloor           int64  `json:"scan_floor"`
	ContinuityGap       bool   `json:"continuity_gap"`
	ContinuityGapReason string `json:"continuity_gap_reason,omitempty"`
	ContinuityGapAt     int64  `json:"continuity_gap_at,omitempty"`
	ResyncCount         int64  `json:"resync_count"`
	RecoveryClass       string `json:"recovery_class,omitempty"`
	RetryAfterAt        int64  `json:"retry_after_at,omitempty"`
	RecoveryAttempts    int64  `json:"recovery_attempts,omitempty"`
	RecoveryReason      string `json:"recovery_reason,omitempty"`
	CreatedAt           int64  `json:"created_at"`
	UpdatedAt           int64  `json:"updated_at"`
}

type RoutineEventScreening struct {
	RoutineID    string `json:"routine_id"`
	EventKey     string `json:"event_key"`
	Disposition  string `json:"disposition"`
	Reason       string `json:"reason,omitempty"`
	OccurrenceID string `json:"occurrence_id,omitempty"`
	EventJSON    string `json:"event_json,omitempty"`
	CreatedAt    int64  `json:"created_at"`
}

func normalizeRoutineSpec(spec RoutineSpec, now int64) RoutineSpec {
	spec.Name = strings.TrimSpace(spec.Name)
	spec.OriginatingAuthority = strings.TrimSpace(spec.OriginatingAuthority)
	spec.CreatedBy = strings.TrimSpace(spec.CreatedBy)
	spec.Steps = append([]RoutineStepSpec{}, spec.Steps...)
	spec.PermittedConnections = append([]RoutineConnectionBinding{}, spec.PermittedConnections...)
	spec.Schedule.Weekdays = append([]string{}, spec.Schedule.Weekdays...)
	if spec.EventTrigger != nil {
		trigger := *spec.EventTrigger
		trigger.RequiredObligations = append([]string{}, trigger.RequiredObligations...)
		spec.EventTrigger = &trigger
	}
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
	spec.SpendPolicy.AdmissionRequire = append([]string{}, spec.SpendPolicy.AdmissionRequire...)
	return spec
}

func validRoutineAction(actionID string) bool {
	switch actionID {
	case "google.drive.search", "google.docs.read", "notion.search", "notion.read_page", "notion.update_page", "notion.append_brief", "github.repo.read", "github.ci.list_runs", "github.pr.read":
		return true
	default:
		return false
	}
}

func validEventFilterText(value string) bool {
	if value == "" {
		return true
	}
	if len(value) > 256 || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n\t") {
		return false
	}
	for index := 0; index < len(value); index++ {
		if value[index] < 0x20 || value[index] == 0x7f {
			return false
		}
	}
	return true
}

func validateEventTriggerSpec(trigger *RoutineEventTrigger) error {
	if trigger == nil {
		return errors.New("event routines require a typed event trigger")
	}
	if trigger.Source != RoutineEventSourceGitHubCIFailure {
		return errors.New("event routine source must be the qualified github.ci.failure source")
	}
	if trigger.ConnectionID == "" || len(trigger.ConnectionID) > 128 || trigger.AccountEpoch == "" || len(trigger.AccountEpoch) > 128 || trigger.GrantID == "" || len(trigger.GrantID) > 128 {
		return errors.New("event trigger requires bounded exact connection, account epoch, and grant IDs")
	}
	if trigger.Owner == "" || trigger.Repo == "" || len(trigger.Owner) > 128 || len(trigger.Repo) > 128 || !safeTargetIdentifier(trigger.Owner) || !safeTargetIdentifier(trigger.Repo) {
		return errors.New("event trigger requires an exact safe owner/repo repository identity")
	}
	if !validEventFilterText(trigger.Workflow) || !validEventFilterText(trigger.Branch) {
		return errors.New("event trigger workflow and branch filters must be bounded control-free text")
	}
	if trigger.PollSeconds < RoutineEventMinPollSeconds || trigger.PollSeconds > RoutineEventMaxPollSeconds {
		return errors.New("event trigger poll cadence must be between 30 seconds and one hour")
	}
	if len(trigger.RelevanceCondition) > 4096 || strings.ContainsAny(trigger.RelevanceCondition, "\x00\r") {
		return errors.New("event trigger relevance condition must be bounded text")
	}
	if trigger.RequiredObligations == nil {
		return errors.New("event trigger required obligations must be an explicit JSON slice")
	}
	if len(trigger.RequiredObligations) > 16 {
		return errors.New("event trigger required obligations are bounded")
	}
	seenObligations := map[string]bool{}
	for _, obligation := range trigger.RequiredObligations {
		if obligation == "" || len(obligation) > 128 || strings.ContainsAny(obligation, "\x00\r\n") || seenObligations[obligation] {
			return errors.New("event trigger required obligations must be distinct bounded single-line markers")
		}
		seenObligations[obligation] = true
	}
	return nil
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
		if err := validateEventTriggerSpec(spec.EventTrigger); err != nil {
			return err
		}
	} else if spec.EventTrigger != nil {
		return errors.New("an event trigger is only valid on an event routine")
	}
	if spec.ScheduleKind != RoutineScheduleEvent {
		if spec.Schedule.Timezone == "" || len(spec.Schedule.Timezone) > 128 {
			return errors.New("routine schedule requires a bounded explicit IANA timezone")
		}
		if _, err := time.LoadLocation(spec.Schedule.Timezone); err != nil {
			return errors.New("routine schedule timezone is not a valid IANA location")
		}
	} else if spec.Schedule.Timezone != "" {
		if len(spec.Schedule.Timezone) > 128 {
			return errors.New("routine schedule requires a bounded explicit IANA timezone")
		}
		if _, err := time.LoadLocation(spec.Schedule.Timezone); err != nil {
			return errors.New("routine schedule timezone is not a valid IANA location")
		}
	}
	if spec.ScheduleKind == RoutineScheduleEvent {
		if spec.Schedule.OnceAt != 0 || spec.Schedule.IntervalSeconds != 0 || spec.Schedule.Hour != 0 || spec.Schedule.Minute != 0 || len(spec.Schedule.Weekdays) != 0 || spec.Schedule.AnchorAt != 0 {
			return errors.New("event routines cannot carry wall-clock timing fields")
		}
	} else {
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
	admissionConfigured := spec.SpendPolicy.AdmissionRole != "" || spec.SpendPolicy.AdmissionPolicyPath != "" || spec.SpendPolicy.AdmissionCoordination != "" || spec.SpendPolicy.AdmissionPreference != "" || len(spec.SpendPolicy.AdmissionRequire) != 0
	if engineSteps == 0 && admissionConfigured {
		return errors.New("routine synthesis admission requires an engine synthesis step")
	}
	if engineSteps > 0 {
		if spec.SpendPolicy.AdmissionRole == "" || len(spec.SpendPolicy.AdmissionRole) > 128 || strings.ContainsAny(spec.SpendPolicy.AdmissionRole, "\x00\r\n\t ") {
			return errors.New("engine synthesis requires a bounded admission role")
		}
		if spec.SpendPolicy.AdmissionPolicyPath == "" || len(spec.SpendPolicy.AdmissionPolicyPath) > 4096 || !filepath.IsAbs(spec.SpendPolicy.AdmissionPolicyPath) || strings.ContainsAny(spec.SpendPolicy.AdmissionPolicyPath, "\x00\r\n") {
			return errors.New("engine synthesis requires an absolute admission policy path")
		}
		if spec.SpendPolicy.AdmissionCoordination != "" && (len(spec.SpendPolicy.AdmissionCoordination) > 4096 || !filepath.IsAbs(spec.SpendPolicy.AdmissionCoordination) || strings.ContainsAny(spec.SpendPolicy.AdmissionCoordination, "\x00\r\n")) {
			return errors.New("routine synthesis admission coordination must be an absolute private directory")
		}
		switch spec.SpendPolicy.AdmissionPreference {
		case "", "preserve-preferred-capacity", "balance-included-capacity", "use-before-reset":
		default:
			return errors.New("routine synthesis admission preference is unknown")
		}
		for _, capability := range spec.SpendPolicy.AdmissionRequire {
			if capability == "" || len(capability) > 128 || strings.ContainsAny(capability, "\x00\r\n\t ") {
				return errors.New("routine synthesis admission capabilities must be bounded single-line tokens")
			}
		}
		if spec.Cwd == "" || len(spec.Cwd) > 4096 || !filepath.IsAbs(spec.Cwd) || strings.ContainsAny(spec.Cwd, "\x00\r\n") {
			return errors.New("engine synthesis requires an absolute execution checkout")
		}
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
	var schedule, steps, bindings, spend, eventTrigger string
	err := row.Scan(&revision.RoutineID, &revision.Revision, &revision.ScheduleKind, &schedule, &revision.OriginatingAuthority, &revision.CreatedBy, &revision.SourceProject, &revision.Cwd, &revision.Prompt, &steps, &bindings, &spend, &revision.CreatedAt, &eventTrigger)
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
	if eventTrigger != "" {
		var trigger RoutineEventTrigger
		if err = json.Unmarshal([]byte(eventTrigger), &trigger); err != nil {
			return revision, err
		}
		trigger.RequiredObligations = append([]string{}, trigger.RequiredObligations...)
		revision.EventTrigger = &trigger
	}
	revision.Schedule.Weekdays = append([]string{}, revision.Schedule.Weekdays...)
	revision.Steps = append([]RoutineStepSpec{}, revision.Steps...)
	revision.PermittedConnections = append([]RoutineConnectionBinding{}, revision.PermittedConnections...)
	revision.SpendPolicy.AdmissionRequire = append([]string{}, revision.SpendPolicy.AdmissionRequire...)
	return revision, nil
}

const routineRevisionColumns = `routine_id,revision,schedule_kind,schedule_spec_json,originating_authority,created_by,source_project,cwd,prompt,steps_json,permitted_connections_json,spend_policy_json,created_at,event_trigger_json`
const routineRevisionColumnsPrefixed = `routine_revisions.routine_id,routine_revisions.revision,routine_revisions.schedule_kind,routine_revisions.schedule_spec_json,routine_revisions.originating_authority,routine_revisions.created_by,routine_revisions.source_project,routine_revisions.cwd,routine_revisions.prompt,routine_revisions.steps_json,routine_revisions.permitted_connections_json,routine_revisions.spend_policy_json,routine_revisions.created_at,routine_revisions.event_trigger_json`

func scanRoutineOccurrence(row interface{ Scan(...any) error }) (RoutineOccurrence, error) {
	var occurrence RoutineOccurrence
	err := row.Scan(&occurrence.OccurrenceID, &occurrence.RoutineID, &occurrence.Revision, &occurrence.TriggerKind, &occurrence.PlannedAt, &occurrence.MissedCount, &occurrence.CoalescedCount, &occurrence.State, &occurrence.DeliveryState, &occurrence.DeliveryAt, &occurrence.TaskID, &occurrence.RunID, &occurrence.ResultID, &occurrence.ManualRequestID, &occurrence.EventKey, &occurrence.EventJSON, &occurrence.CreatedAt, &occurrence.UpdatedAt)
	return occurrence, err
}

const routineOccurrenceColumns = `occurrence_id,routine_id,revision,trigger_kind,planned_at,missed_count,coalesced_count,state,delivery_state,delivery_at,task_id,run_id,result_id,manual_request_id,event_key,event_json,created_at,updated_at`

func scanRoutineDelivery(row interface{ Scan(...any) error }) (RoutineDelivery, error) {
	var delivery RoutineDelivery
	err := row.Scan(&delivery.DeliveryID, &delivery.OccurrenceID, &delivery.RoutineID, &delivery.Space, &delivery.State, &delivery.Attempts, &delivery.LastError, &delivery.DeliveredAt, &delivery.CreatedAt, &delivery.UpdatedAt)
	return delivery, err
}

const routineDeliveryColumns = `routine_deliveries.delivery_id,routine_deliveries.occurrence_id,routine_deliveries.routine_id,spaces.name,routine_deliveries.state,routine_deliveries.attempts,routine_deliveries.last_error,routine_deliveries.delivered_at,routine_deliveries.created_at,routine_deliveries.updated_at`

func scanRoutineRun(row interface{ Scan(...any) error }) (RoutineRun, error) {
	var run RoutineRun
	err := row.Scan(&run.RunID, &run.OccurrenceID, &run.RoutineID, &run.Revision, &run.TaskID, &run.State, &run.CurrentStepIndex, &run.PendingQuestionID, &run.ResultID, &run.ErrorText, &run.StartedAt, &run.FinishedAt, &run.RecoveryClass, &run.RetryAfterAt, &run.RecoveryAttempts, &run.RecoveryReason)
	return run, err
}

const routineRunColumns = `run_id,occurrence_id,routine_id,revision,task_id,state,current_step_index,pending_question_id,result_id,error_text,started_at,finished_at,recovery_class,retry_after_at,recovery_attempts,recovery_reason`

func scanRoutineStep(row interface{ Scan(...any) error }) (RoutineStep, error) {
	var step RoutineStep
	var output, receipt string
	err := row.Scan(&step.RunID, &step.StepIndex, &step.StepID, &step.Kind, &step.State, &step.ActionCallID, &step.IdempotencyKey, &output, &receipt, &step.ErrorText, &step.DispatchedAt, &step.CreatedAt, &step.UpdatedAt, &step.SettlementQuestionID)
	if err != nil {
		return step, err
	}
	step.Output = jsontext.Value(output)
	step.Receipt = jsontext.Value(receipt)
	return step, nil
}

const routineStepColumns = `run_id,step_index,step_id,kind,state,action_call_id,idempotency_key,output_json,receipt_json,error_text,dispatched_at,created_at,updated_at,settlement_question_id`

func routineSpecJSON(spec RoutineSpec) (schedule, steps, bindings, spend, eventTrigger string, err error) {
	var encoded []byte
	if encoded, err = json.Marshal(spec.Schedule); err != nil {
		return "", "", "", "", "", err
	}
	schedule = string(encoded)
	if encoded, err = json.Marshal(append([]RoutineStepSpec{}, spec.Steps...)); err != nil {
		return "", "", "", "", "", err
	}
	steps = string(encoded)
	if encoded, err = json.Marshal(append([]RoutineConnectionBinding{}, spec.PermittedConnections...)); err != nil {
		return "", "", "", "", "", err
	}
	bindings = string(encoded)
	if encoded, err = json.Marshal(spec.SpendPolicy); err != nil {
		return "", "", "", "", "", err
	}
	spend = string(encoded)
	if spec.EventTrigger != nil {
		if encoded, err = json.Marshal(spec.EventTrigger); err != nil {
			return "", "", "", "", "", err
		}
		eventTrigger = string(encoded)
	}
	return schedule, steps, bindings, spend, eventTrigger, nil
}

func scanRoutineEventCursor(row interface{ Scan(...any) error }) (RoutineEventCursor, error) {
	var cursor RoutineEventCursor
	var baseline, gap int64
	err := row.Scan(&cursor.RoutineID, &cursor.Source, &cursor.ConnectionID, &cursor.AccountEpoch, &cursor.Owner, &cursor.Repo, &cursor.Cursor, &baseline, &cursor.CursorGeneration, &cursor.CursorUpdatedAt, &cursor.LastPollAt, &cursor.NextPollAt, &cursor.RetainedWindow, &cursor.ScanFloor, &gap, &cursor.ContinuityGapReason, &cursor.ContinuityGapAt, &cursor.ResyncCount, &cursor.RecoveryClass, &cursor.RetryAfterAt, &cursor.RecoveryAttempts, &cursor.RecoveryReason, &cursor.CreatedAt, &cursor.UpdatedAt)
	cursor.BaselineEstablished = baseline != 0
	cursor.ContinuityGap = gap != 0
	return cursor, err
}

const routineEventCursorColumns = `routine_id,source,connection_id,account_epoch,owner,repo,cursor,baseline_established,cursor_generation,cursor_updated_at,last_poll_at,next_poll_at,retained_window,scan_floor,continuity_gap,continuity_gap_reason,continuity_gap_at,resync_count,recovery_class,retry_after_at,recovery_attempts,recovery_reason,created_at,updated_at`

const routineEventCursorColumnsPrefixed = `routine_event_cursors.routine_id,routine_event_cursors.source,routine_event_cursors.connection_id,routine_event_cursors.account_epoch,routine_event_cursors.owner,routine_event_cursors.repo,routine_event_cursors.cursor,routine_event_cursors.baseline_established,routine_event_cursors.cursor_generation,routine_event_cursors.cursor_updated_at,routine_event_cursors.last_poll_at,routine_event_cursors.next_poll_at,routine_event_cursors.retained_window,routine_event_cursors.scan_floor,routine_event_cursors.continuity_gap,routine_event_cursors.continuity_gap_reason,routine_event_cursors.continuity_gap_at,routine_event_cursors.resync_count,routine_event_cursors.recovery_class,routine_event_cursors.retry_after_at,routine_event_cursors.recovery_attempts,routine_event_cursors.recovery_reason,routine_event_cursors.created_at,routine_event_cursors.updated_at`

func scanRoutineEventScreening(row interface{ Scan(...any) error }) (RoutineEventScreening, error) {
	var screening RoutineEventScreening
	err := row.Scan(&screening.RoutineID, &screening.EventKey, &screening.Disposition, &screening.Reason, &screening.OccurrenceID, &screening.EventJSON, &screening.CreatedAt)
	return screening, err
}

const routineEventScreeningColumns = `routine_id,event_key,disposition,reason,occurrence_id,event_json,created_at`

func activeRoutineRunState(state string) bool {
	return slices.Contains([]string{RoutineRunRunning, RoutineRunWaitingQuestion, RoutineRunWaitingRecovery}, state)
}

func scanOptionalRoutineRevision(ctx context.Context, tx *sql.Tx, routineID string, revision int64) (RoutineRevision, error) {
	return scanRoutineRevision(tx.QueryRowContext(ctx, `SELECT `+routineRevisionColumns+` FROM routine_revisions WHERE routine_id=? AND revision=?`, routineID, revision))
}
