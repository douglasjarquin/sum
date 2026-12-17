package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
)

// invokeViewAction routes a declared custom-view action through exactly the
// built-in host command handlers. The view is only an allowlist declaration;
// every revision, state, settlement, and authority guard remains in the target
// command implementation.
func (h *Host) invokeViewAction(ctx context.Context, req protocol.Request) protocol.Response {
	response := emptyProtocolResponse(false)
	if req.Name == "" || len(req.Name) > 128 || req.Operation == "" {
		response.Error = "view name and declared action are required"
		return response
	}
	view, err := h.store.InspectView(ctx, req.Space, req.Name)
	if err != nil {
		response.Error = err.Error()
		return response
	}
	if !slices.Contains(view.Spec.Actions, req.Operation) {
		response.Error = fmt.Sprintf("view %q does not declare action %q", req.Name, req.Operation)
		return response
	}
	inner := req
	inner.Name = ""
	inner.Operation = ""
	switch req.Operation {
	case "queue_task":
		inner.Command = "queue-task"
		return h.handleTask(inner)
	case "park_task":
		inner.Command = "park-task"
		return h.handleTask(inner)
	case "resume_task":
		inner.Command = "resume-task"
		return h.handleTask(inner)
	case "cancel_task":
		inner.Command = "cancel-task"
		return h.handleTask(inner)
	case "attach_worker":
		inner.Command = "attach-worker"
		return h.handleTask(inner)
	case "answer_decision":
		kind := strings.ToLower(strings.TrimSpace(req.Kind))
		if kind != "task" && kind != "memory" {
			response.Error = "answer_decision requires explicit kind (task or memory)"
			return response
		}
		if req.DecisionID <= 0 || req.DecisionRevision <= 0 {
			response.Error = "answer_decision requires positive decision id and revision"
			return response
		}
		if kind == "task" {
			if req.TaskID <= 0 {
				response.Error = "answer_decision kind task requires a positive task id"
				return response
			}
			inner.Command = "settle-decision"
			return h.handleTask(inner)
		}
		if req.TaskID != 0 {
			response.Error = "answer_decision kind memory refuses a nonzero task id"
			return response
		}
		answer := strings.ToLower(strings.TrimSpace(req.Text))
		var err error
		switch answer {
		case "y", "yes", "accept":
			err = h.store.AcceptMemory(ctx, req.Space, req.DecisionID, req.DecisionRevision, req.TargetRevision, true)
		case "n", "no", "reject":
			err = h.store.RejectMemory(ctx, req.Space, req.DecisionID, req.DecisionRevision, req.TargetRevision, true)
		default:
			err = errors.New("memory decision answer must be accept/yes/y or reject/no/n")
		}
		if err != nil {
			response.Error = err.Error()
		}
		return response
	case "answer_provider_question":
		if err := h.store.ProviderQuestionInSpace(ctx, req.Space, req.QuestionID); err != nil {
			response.Error = err.Error()
			return response
		}
		inner.Command = "settle-provider-question"
		return h.handleConnectionCommand(inner)
	case "inspect_result":
		inner.Command = "inspect-result"
		inspection, inspectErr := h.inspectResult(ctx, req.Space, req.ResultID)
		if inspectErr != nil {
			response.Error = inspectErr.Error()
			return response
		}
		response.Result = &inspection.Result
		response.ResultInspection = &inspection
		return response
	case "run_routine":
		if req.RequestID == "" {
			response.Error = "manual routine view action requires a stable request id"
			return response
		}
		inner.Command = "routine-run"
		inner.RequestID = req.RequestID + ":routine-run"
		innerResponse := h.handleRoutineCommand(inner)
		if innerResponse.Error == "" {
			h.notifyRoutineService()
		}
		return innerResponse
	case "pause_routine":
		inner.Command = "routine-pause"
		innerResponse := h.handleRoutineCommand(inner)
		if innerResponse.Error == "" {
			h.notifyRoutineService()
		}
		return innerResponse
	case "resume_routine":
		inner.Command = "routine-resume"
		innerResponse := h.handleRoutineCommand(inner)
		if innerResponse.Error == "" {
			h.notifyRoutineService()
		}
		return innerResponse
	default:
		response.Error = errors.New("unknown view action").Error()
		return response
	}
}
