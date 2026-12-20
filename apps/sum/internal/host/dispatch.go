package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

func (h *Host) getBackend() engine.Backend {
	h.backendMu.RLock()
	defer h.backendMu.RUnlock()
	return h.backend
}

// ConfigureBackend starts one serialized dispatcher; call it before serving clients.
func (h *Host) ConfigureBackend(backend engine.Backend) error {
	if backend == nil {
		return errors.New("backend must be configured exactly once")
	}
	h.backendMu.Lock()
	if h.backend != nil {
		h.backendMu.Unlock()
		return errors.New("backend must be configured exactly once")
	}
	h.backend = backend
	h.backendMu.Unlock()
	h.workerCtx, h.workerCancel = context.WithCancel(context.Background())
	h.worker.Add(1)
	go h.dispatchLoop()
	h.wakeWorker()
	return nil
}
func (h *Host) wakeWorker() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}
func (h *Host) cancelBackend(id int64) {
	if h.getBackend() == nil {
		return
	}
	if err := h.getBackend().Cancel(context.Background(), engine.Attempt{ID: id}); err != nil {
		h.activeMu.Lock()
		if h.activeID == id && h.activeCancel != nil {
			h.activeCancel()
		}
		h.activeMu.Unlock()
	}
}
func (h *Host) dispatchLoop() {
	defer h.worker.Done()
	backend := h.getBackend()
	if backend == nil {
		return
	}
	for {
		select {
		case <-h.workerCtx.Done():
			return
		case <-h.wake:
		}
		for {
			attempt, err := h.store.NextPending(h.workerCtx)
			if err != nil || attempt.ID == 0 {
				break
			}
			var token [16]byte
			if _, err = rand.Read(token[:]); err != nil {
				return
			}
			ref := hex.EncodeToString(token[:])
			attempt.BackendRef = ref
			ctx, cancel := context.WithCancel(h.workerCtx)
			h.activeMu.Lock()
			h.activeID = attempt.ID
			h.activeCancel = cancel
			h.activeMu.Unlock()
			if err = h.store.BeginDispatch(ctx, attempt.ID, ref); err != nil {
				cancel()
				h.clearActive(attempt.ID)
				if errors.Is(err, context.Canceled) {
					return
				}
				continue
			}
			var ordinal int64
			var eventMu sync.Mutex
			outcome, dispatchErr := backend.Dispatch(ctx, attempt, func(event engine.Event) (string, error) {
				eventMu.Lock()
				defer eventMu.Unlock()
				switch event.Kind {
				case "session":
					if err := h.store.AttachBackendSession(ctx, attempt.ID, ref, event.Text); err != nil {
						return "", err
					}
					ref = event.Text
					return "", nil
				case "delta":
					ordinal++
					return "", h.store.AppendAssistantChunk(ctx, attempt.ID, ref, ordinal, event.Text)
				case "tool_call":
					result, err := h.handleTool(ctx, attempt, event)
					if errors.Is(err, store.ErrStale) {
						receipt, refusalErr := h.store.RefuseCanceledTool(ctx, attempt.Space, attempt.ID, event.ToolCallID, event.ToolName, event.ToolInput)
						if refusalErr != nil {
							return "", refusalErr
						}
						return receipt.Outcome, nil
					}
					return result, err
				default:
					return "", errors.New("unsupported backend event")
				}
			})
			cancel()
			h.clearActive(attempt.ID)
			if dispatchErr == nil && outcome.Status == "completed" {
				err = h.store.FinishAttempt(context.Background(), attempt.ID, ref, "completed")
			} else if dispatchErr == nil && outcome.Status == "canceled" {
				err = h.store.FinishCanceled(context.Background(), attempt.ID, ref)
			} else {
				fmt.Fprintln(os.Stderr, "sum: engine outcome could not be confirmed")
				err = h.store.MarkUncertain(context.Background(), attempt.ID, ref)
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				_ = h.store.MarkUncertain(context.Background(), attempt.ID, ref)
			}
			if h.workerCtx.Err() != nil {
				return
			}
		}
	}
}
func (h *Host) clearActive(id int64) {
	h.activeMu.Lock()
	defer h.activeMu.Unlock()
	if h.activeID == id {
		h.activeID = 0
		h.activeCancel = nil
	}
}
func decodeTool(raw json.RawMessage, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("invalid tool arguments")
	}
	return nil
}
func (h *Host) handleTool(ctx context.Context, attempt engine.Attempt, event engine.Event) (string, error) {
	switch event.ToolName {
	case "lookup_memory":
		var input struct {
			Name        string `json:"name"`
			Scope       string `json:"scope"`
			ProjectRoot string `json:"project_root"`
		}
		if err := decodeTool(event.ToolInput, &input); err != nil || input.Name == "" || len(input.Name) > 128 || len(input.ProjectRoot) > 4096 {
			return h.refuseTool(ctx, attempt, event)
		}
		if input.Scope == "" && input.ProjectRoot != "" {
			input.Scope = "project"
		}
		validScope := input.Scope == "" || input.Scope == "space" || input.Scope == "project"
		validRoot := (input.Scope != "space" || input.ProjectRoot == "") && (input.Scope != "project" || (input.ProjectRoot != "" && filepath.IsAbs(input.ProjectRoot)))
		if !validScope || !validRoot {
			return h.refuseTool(ctx, attempt, event)
		}
		receipt, err := h.store.LookupMemoryTool(ctx, attempt.Space, attempt.ID, event.ToolCallID, input.Name, input.Scope, input.ProjectRoot)
		if err != nil {
			return "", err
		}
		return receipt.Outcome, nil
	case "propose_memory":
		var input struct {
			Name     string `json:"name"`
			Content  string `json:"content"`
			Revision int64  `json:"revision"`
		}
		if err := decodeTool(event.ToolInput, &input); err != nil || input.Name == "" || len(input.Name) > 128 || len(input.Content) > 64*1024 || input.Revision < 0 {
			return h.refuseTool(ctx, attempt, event)
		}
		receipt, err := h.store.ProposeMemoryTool(ctx, attempt.Space, attempt.ID, event.ToolCallID, input.Name, input.Content, input.Revision)
		if err != nil {
			return "", err
		}
		return receipt.Outcome, nil
	case "list_routine_connections", "save_routine_draft", "preview_routine", "inspect_routine", "enable_routine", "resume_routine", "pause_routine":
		return h.handleRoutineTool(ctx, attempt, event)
	case "list_views", "save_custom_view", "inspect_view":
		return h.handleViewTool(ctx, attempt, event)
	case "delegate_task":
		return h.handleDelegationTool(ctx, attempt, event)
	default:
		return h.refuseTool(ctx, attempt, event)
	}
}
func (h *Host) refuseTool(ctx context.Context, attempt engine.Attempt, event engine.Event) (string, error) {
	receipt, err := h.store.RefuseTool(ctx, attempt.Space, attempt.ID, event.ToolCallID, event.ToolName, event.ToolInput)
	if err != nil {
		return "", err
	}
	return receipt.Outcome, nil
}
