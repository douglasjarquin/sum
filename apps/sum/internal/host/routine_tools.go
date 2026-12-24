package host

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type routineToolOperation func(context.Context) (any, error)

type routineToolError struct {
	Error string `json:"error"`
}

func (h *Host) invokeRoutineTool(ctx context.Context, attempt engine.Attempt, event engine.Event, operation routineToolOperation) (string, error) {
	receipt, found, err := h.store.PrepareToolCall(ctx, attempt.Space, attempt.ID, event.ToolCallID, event.ToolName, event.ToolInput)
	if err != nil {
		return "", err
	}
	if found {
		return receipt.Outcome, nil
	}
	value, operationErr := operation(ctx)
	var outcome []byte
	if operationErr != nil {
		outcome, err = jsonv2.Marshal(routineToolError{Error: operationErr.Error()})
	} else {
		outcome, err = jsonv2.Marshal(value)
	}
	if err != nil {
		return "", err
	}
	if len(outcome) > 256*1024 {
		outcome, err = jsonv2.Marshal(routineToolError{Error: "tool result exceeds the 256 KiB receipt boundary"})
		if err != nil {
			return "", err
		}
	}
	receipt, err = h.store.CommitToolCall(ctx, attempt.Space, attempt.ID, event.ToolCallID, event.ToolName, event.ToolInput, string(outcome))
	if err != nil {
		return "", err
	}
	return receipt.Outcome, nil
}

func decodeThreadRoutineSpec(raw json.RawMessage) (store.RoutineSpec, error) {
	var spec store.RoutineSpec
	if len(raw) == 0 || len(raw) > 64*1024 || !json.Valid(raw) {
		return spec, errors.New("routine spec must be a bounded JSON object")
	}
	if err := jsonv2.Unmarshal(raw, &spec, jsonv2.RejectUnknownMembers(true)); err != nil {
		return spec, err
	}
	return spec, nil
}

func routineThreadAuthority(attempt engine.Attempt) string {
	if attempt.ThreadID != "" {
		return "thread:" + attempt.ThreadID
	}
	return fmt.Sprintf("thread-attempt:%d", attempt.ID)
}

func validRoutineToolID(value string) bool {
	return value != "" && len(value) <= 128
}

func (h *Host) routineConnectionCatalog(ctx context.Context) (any, error) {
	type outcome struct {
		Connections []store.Connection      `json:"connections"`
		Grants      []store.ConnectionGrant `json:"grants"`
	}
	connections, err := h.store.ListConnections(ctx)
	if err != nil {
		return outcome{Connections: []store.Connection{}, Grants: []store.ConnectionGrant{}}, err
	}
	active := make(map[string]store.Connection)
	filtered := make([]store.Connection, 0, len(connections))
	for _, connection := range connections {
		if connection.Status == store.ConnectionActive && connection.RemovedAt == 0 {
			active[connection.ConnectionID] = connection
			filtered = append(filtered, connection)
		}
	}
	allGrants, err := h.store.ListConnectionGrants(ctx, "")
	if err != nil {
		return outcome{Connections: []store.Connection{}, Grants: []store.ConnectionGrant{}}, err
	}
	now := h.currentTime().UnixMilli()
	grants := make([]store.ConnectionGrant, 0, len(allGrants))
	for _, grant := range allGrants {
		connection, ok := active[grant.ConnectionID]
		if !ok || grant.AccountEpoch != connection.AccountEpoch || grant.GrantKind != "standing" || grant.RevokedAt != 0 || (grant.ExpiresAt != 0 && grant.ExpiresAt <= now) || !slices.Contains(connection.SupportedActions, grant.ActionID) {
			continue
		}
		grants = append(grants, grant)
	}
	return outcome{Connections: auth.ReportConnections(ctx, h.custody, filtered), Grants: grants}, nil
}

type saveRoutineToolInput struct {
	Spec json.RawMessage `json:"spec"`
}

type previewRoutineToolInput struct {
	RoutineID string          `json:"routine_id,omitempty"`
	Spec      json.RawMessage `json:"spec,omitempty"`
	Limit     int64           `json:"limit,omitempty"`
}

type inspectRoutineToolInput struct {
	RoutineID string `json:"routine_id"`
}

type controlRoutineToolInput struct {
	RoutineID      string `json:"routine_id"`
	TargetRevision int64  `json:"target_revision"`
}

func (h *Host) handleRoutineTool(ctx context.Context, attempt engine.Attempt, event engine.Event) (string, error) {
	switch event.ToolName {
	case "list_routine_connections":
		var input struct{}
		if err := decodeTool(event.ToolInput, &input); err != nil {
			return h.refuseTool(ctx, attempt, event)
		}
		return h.invokeRoutineTool(ctx, attempt, event, h.routineConnectionCatalog)
	case "save_routine_draft":
		var input saveRoutineToolInput
		if err := decodeTool(event.ToolInput, &input); err != nil {
			return h.refuseTool(ctx, attempt, event)
		}
		spec, err := decodeThreadRoutineSpec(input.Spec)
		if err != nil {
			return h.refuseTool(ctx, attempt, event)
		}
		return h.invokeRoutineTool(ctx, attempt, event, func(ctx context.Context) (any, error) {
			spec.OriginatingAuthority = routineThreadAuthority(attempt)
			spec.CreatedBy = "thread-user"
			now := h.currentTime().UnixMilli()
			requestID := fmt.Sprintf("thread-routine-create:%d:%s", attempt.ID, event.ToolCallID)
			routine, revision, err := h.store.CreateRoutine(ctx, attempt.Space, requestID, spec, now)
			if err != nil {
				return nil, err
			}
			preview, previewErr := routinePreview(revision, h.currentTime(), 5)
			if preview == nil {
				preview = []store.RoutineFirePreview{}
			}
			previewError := ""
			if previewErr != nil {
				previewError = previewErr.Error()
			}
			return struct {
				Routine      store.Routine              `json:"routine"`
				Revision     store.RoutineRevision      `json:"revision"`
				Preview      []store.RoutineFirePreview `json:"preview"`
				PreviewError string                     `json:"preview_error,omitempty"`
			}{Routine: routine, Revision: revision, Preview: preview, PreviewError: previewError}, nil
		})
	case "preview_routine":
		var input previewRoutineToolInput
		if err := decodeTool(event.ToolInput, &input); err != nil || (input.RoutineID == "" && len(input.Spec) == 0) || (input.RoutineID != "" && len(input.Spec) != 0) {
			return h.refuseTool(ctx, attempt, event)
		}
		if input.RoutineID != "" && !validRoutineToolID(input.RoutineID) {
			return h.refuseTool(ctx, attempt, event)
		}
		var spec store.RoutineSpec
		var err error
		if len(input.Spec) != 0 {
			spec, err = decodeThreadRoutineSpec(input.Spec)
			if err != nil {
				return h.refuseTool(ctx, attempt, event)
			}
		}
		return h.invokeRoutineTool(ctx, attempt, event, func(ctx context.Context) (any, error) {
			var revision store.RoutineRevision
			if input.RoutineID != "" {
				_, current, err := h.store.InspectRoutine(ctx, attempt.Space, input.RoutineID)
				if err != nil {
					return nil, err
				}
				revision = current
			} else {
				revision = store.RoutineRevision{ScheduleKind: spec.ScheduleKind, Schedule: spec.Schedule}
				if revision.ScheduleKind == store.RoutineScheduleInterval && revision.Schedule.AnchorAt == 0 {
					revision.Schedule.AnchorAt = h.currentTime().UnixMilli()
				}
			}
			preview, err := routinePreview(revision, h.currentTime(), input.Limit)
			if err != nil {
				return nil, err
			}
			return struct {
				Preview []store.RoutineFirePreview `json:"preview"`
			}{Preview: append([]store.RoutineFirePreview{}, preview...)}, nil
		})
	case "inspect_routine":
		var input inspectRoutineToolInput
		if err := decodeTool(event.ToolInput, &input); err != nil || !validRoutineToolID(input.RoutineID) {
			return h.refuseTool(ctx, attempt, event)
		}
		return h.invokeRoutineTool(ctx, attempt, event, func(ctx context.Context) (any, error) {
			view, err := h.store.InspectRoutineView(ctx, attempt.Space, input.RoutineID)
			if err != nil {
				return nil, err
			}
			return struct {
				View store.RoutineView `json:"view"`
			}{View: view}, nil
		})
	case "enable_routine", "resume_routine", "pause_routine":
		var input controlRoutineToolInput
		if err := decodeTool(event.ToolInput, &input); err != nil || !validRoutineToolID(input.RoutineID) || input.TargetRevision <= 0 {
			return h.refuseTool(ctx, attempt, event)
		}
		return h.invokeRoutineTool(ctx, attempt, event, func(ctx context.Context) (any, error) {
			routine, revision, err := h.store.InspectRoutine(ctx, attempt.Space, input.RoutineID)
			if err != nil {
				return nil, err
			}
			if routine.CurrentRevision != input.TargetRevision {
				return nil, store.ErrStale
			}
			now := h.currentTime().UnixMilli()
			switch event.ToolName {
			case "enable_routine":
				if routine.State != store.RoutineEnabled {
					var next int64
					next, err = routineNextFire(h, revision, h.currentTime())
					if err != nil {
						return nil, err
					}
					routine, err = h.store.EnableRoutine(ctx, attempt.Space, input.RoutineID, input.TargetRevision, next, now)
					if err != nil {
						return nil, err
					}
					h.notifyRoutineService()
				}
			case "resume_routine":
				if routine.State != store.RoutineEnabled {
					var next int64
					next, err = routineNextFire(h, revision, h.currentTime())
					if err != nil {
						return nil, err
					}
					routine, err = h.store.ResumeRoutine(ctx, attempt.Space, input.RoutineID, input.TargetRevision, next, now)
					if err != nil {
						return nil, err
					}
					h.notifyRoutineService()
				}
			case "pause_routine":
				if routine.State != store.RoutinePaused {
					routine, err = h.store.PauseRoutine(ctx, attempt.Space, input.RoutineID, input.TargetRevision, now)
					if err != nil {
						return nil, err
					}
				}
			}
			preview, previewErr := routinePreview(revision, h.currentTime(), 5)
			if preview == nil {
				preview = []store.RoutineFirePreview{}
			}
			previewError := ""
			if previewErr != nil {
				previewError = previewErr.Error()
			}
			return struct {
				Routine      store.Routine              `json:"routine"`
				Preview      []store.RoutineFirePreview `json:"preview"`
				PreviewError string                     `json:"preview_error,omitempty"`
			}{Routine: routine, Preview: preview, PreviewError: previewError}, nil
		})
	default:
		return h.refuseTool(ctx, attempt, event)
	}
}
