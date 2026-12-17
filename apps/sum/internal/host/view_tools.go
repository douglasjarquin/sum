package host

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type saveCustomViewToolInput struct {
	Name             string          `json:"name"`
	Spec             json.RawMessage `json:"spec"`
	ExpectedRevision int64           `json:"expected_revision"`
}

type inspectViewToolInput struct {
	Name string `json:"name"`
}

func validViewToolName(name string) bool { return name != "" && len(name) <= 128 }

func (h *Host) handleViewTool(ctx context.Context, attempt engine.Attempt, event engine.Event) (string, error) {
	switch event.ToolName {
	case "list_views":
		var input struct{}
		if err := decodeTool(event.ToolInput, &input); err != nil {
			return h.refuseTool(ctx, attempt, event)
		}
		return h.invokeRoutineTool(ctx, attempt, event, func(ctx context.Context) (any, error) {
			views, err := h.store.ListViews(ctx, attempt.Space)
			if views == nil {
				views = []store.View{}
			}
			if err != nil {
				return nil, err
			}
			return struct {
				Views []store.View `json:"views"`
			}{Views: views}, nil
		})
	case "inspect_view":
		var input inspectViewToolInput
		if err := decodeTool(event.ToolInput, &input); err != nil || !validViewToolName(input.Name) {
			return h.refuseTool(ctx, attempt, event)
		}
		return h.invokeRoutineTool(ctx, attempt, event, func(ctx context.Context) (any, error) {
			view, err := h.store.InspectView(ctx, attempt.Space, input.Name)
			if err != nil {
				return nil, err
			}
			return struct {
				View store.View `json:"view"`
			}{View: view}, nil
		})
	case "save_custom_view":
		var input saveCustomViewToolInput
		if err := decodeTool(event.ToolInput, &input); err != nil || !validViewToolName(input.Name) || len(input.Spec) == 0 || input.ExpectedRevision < 0 {
			return h.refuseTool(ctx, attempt, event)
		}
		return h.invokeRoutineTool(ctx, attempt, event, func(ctx context.Context) (any, error) {
			requestID := fmt.Sprintf("thread-view-save:%d:%s", attempt.ID, event.ToolCallID)
			view, err := h.store.SaveCustomView(ctx, attempt.Space, requestID, input.Name, input.Spec, input.ExpectedRevision, routineThreadAuthority(attempt), h.currentTime().UnixMilli())
			if err != nil {
				return nil, err
			}
			return struct {
				View store.View `json:"view"`
			}{View: view}, nil
		})
	default:
		return h.refuseTool(ctx, attempt, event)
	}
}
