package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/admission"
	"github.com/douglasjarquin/sum/apps/sum/internal/engine"
	"github.com/douglasjarquin/sum/apps/sum/internal/protocol"
	routineexec "github.com/douglasjarquin/sum/apps/sum/internal/routines"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

const routineAttemptBase int64 = 1 << 40

func ensureRoutineResponseSlices(response *protocol.Response) {
	if response.Memories == nil {
		response.Memories = []store.Memory{}
	}
	if response.ServedSources == nil {
		response.ServedSources = []store.ServedSource{}
	}
	if response.Views == nil {
		response.Views = []store.View{}
	}
	if response.Results == nil {
		response.Results = []store.Result{}
	}
	if response.Spaces == nil {
		response.Spaces = []string{}
	}
	if response.SkillSources == nil {
		response.SkillSources = []store.SkillSource{}
	}
	if response.Projects == nil {
		response.Projects = []store.Project{}
	}
	if response.Connections == nil {
		response.Connections = []store.Connection{}
	}
	if response.ConnectionGrants == nil {
		response.ConnectionGrants = []store.ConnectionGrant{}
	}
	if response.ProviderQuestions == nil {
		response.ProviderQuestions = []store.ProviderQuestion{}
	}
	if response.RoutinePreview == nil {
		response.RoutinePreview = []store.RoutineFirePreview{}
	}
	if response.RoutineViews == nil {
		response.RoutineViews = []store.RoutineView{}
	}
	if response.PausedRoutines == nil {
		response.PausedRoutines = []store.Routine{}
	}
}

func routineCommand(command string) bool {
	switch command {
	case "routine-create", "routine-revise", "routine-preview", "routine-enable", "routine-list", "routine-inspect", "routine-history", "routine-run-inspect", "routine-run", "routine-run-cancel", "routine-pause", "routine-resume", "routine-pause-all", "routine-delete":
		return true
	default:
		return false
	}
}

func routineHostTime(h *Host) time.Time {
	if h != nil {
		return h.currentTime().UTC()
	}
	return time.Now().UTC()
}

type hostRoutineSynthesizer struct {
	host *Host
}

func (s hostRoutineSynthesizer) Synthesize(ctx context.Context, request routineexec.SynthesisRequest) (text string, err error) {
	if s.host == nil {
		return "", errors.New("routine synthesis requires a configured qualified engine")
	}
	if request.RunID <= 0 || request.StepIndex < 0 || request.StepIndex >= 64 || request.RunID > (int64(1<<63-1)-routineAttemptBase-request.StepIndex)/64 {
		return "", errors.New("invalid routine synthesis attempt identity")
	}
	attemptID := routineAttemptBase + request.RunID*64 + request.StepIndex
	if attemptID < routineAttemptBase {
		return "", errors.New("routine synthesis attempt identity overflow")
	}
	if err = validateRoutineSynthesisAdmissionRequest(request); err != nil {
		return "", err
	}
	admissionRequest, err := s.acquireRoutineSynthesisAdmission(ctx, request)
	if err != nil {
		return "", err
	}
	admissionTask, err := s.validateLiveRoutineSynthesisAdmission(ctx, request)
	if err != nil {
		return "", err
	}
	failBeforeClaim := func(cause error) error {
		if releaseErr := s.releaseRoutineSynthesisAdmission(ctx, admissionRequest); releaseErr != nil {
			return errors.Join(cause, releaseErr)
		}
		return cause
	}
	admittedExecution, err := executionEvidenceFromAdmissionAttempt(admissionTask.Selection.AdmissionAttempt)
	if err != nil {
		return "", failBeforeClaim(err)
	}
	backend := s.host.getBackend()
	if backend == nil {
		return "", failBeforeClaim(errors.New("routine synthesis requires a configured qualified engine"))
	}
	if request.SpendPolicy.Route != "" && admittedExecution.Route != request.SpendPolicy.Route {
		return "", failBeforeClaim(errors.New("admitted synthesis route does not match the routine spend policy"))
	}
	if err = exactBackendExecutionIdentity(backend, admittedExecution); err != nil {
		return "", failBeforeClaim(err)
	}
	admissionTask, err = s.claimLiveRoutineSynthesisAdmission(ctx, request, admissionTask, attemptID)
	if err != nil {
		return "", synthesisAdmissionLiveWait(err)
	}
	settlementEvidence := admission.Failed
	defer func() {
		// The inference context may already be canceled. Settle through a fresh
		// bounded context so completion, backend errors, cancellation, and panic
		// unwinding all attempt exactly the same durable admission cleanup.
		if settleErr := s.settleRoutineSynthesisAdmission(ctx, request, attemptID, settlementEvidence); settleErr != nil {
			if err == nil {
				err = settleErr
			} else {
				err = errors.Join(err, settleErr)
			}
		}
	}()
	var output strings.Builder
	outcome, dispatchErr := backend.Dispatch(ctx, engine.Attempt{ID: attemptID, Space: request.Space, Message: request.Prompt, History: []engine.Message{}, Execution: admittedExecution}, func(event engine.Event) (string, error) {
		switch event.Kind {
		case "session":
			return "", nil
		case "delta":
			if int64(output.Len()+len(event.Text)) > request.MaxOutputBytes {
				return "", errors.New("routine engine synthesis exceeds the spend policy output bound")
			}
			output.WriteString(event.Text)
			return "", nil
		case "tool_call":
			return "", errors.New("routine synthesis does not permit engine tools")
		default:
			return "", errors.New("unsupported routine synthesis engine event")
		}
	})
	if dispatchErr != nil {
		return "", dispatchErr
	}
	if outcome.Status != "completed" {
		return "", fmt.Errorf("routine synthesis engine ended with status %s", outcome.Status)
	}
	settlementEvidence = admission.Settled
	return output.String(), nil
}

func (h *Host) configureRoutineService() {
	synthesizer := hostRoutineSynthesizer{host: h}
	now := func() time.Time { return routineHostTime(h) }
	h.routineService = routineexec.NewService(h.shutdownCtx, h.store, h.gateway, synthesizer, now, hostEventScreener{host: h})
}

// startRoutineService registers the scheduler loop under the same admission
// lock Close uses, so the loop either joins Close's worker wait or never starts.
func (h *Host) startRoutineService() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing || h.routineStarted || h.routineService == nil {
		return
	}
	h.routineStarted = true
	h.worker.Add(1)
	go h.routineLoop()
}

func (h *Host) routineLoop() {
	defer h.worker.Done()
	if h.routineService == nil {
		return
	}
	h.routineService.Notify()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-h.shutdownCtx.Done():
			return
		case <-h.routineService.Signals():
			h.runRoutineTick()
		case <-ticker.C:
			h.runRoutineTick()
		}
	}
}

func (h *Host) runRoutineTick() {
	ctx, cancel := context.WithTimeout(h.shutdownCtx, 30*time.Second)
	err := h.routineService.Tick(ctx)
	cancel()
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "sum: routine scheduler:", err)
	}
}

func (h *Host) TickRoutines(ctx context.Context) error {
	if h.routineService == nil {
		return errors.New("routine service is not configured")
	}
	return h.routineService.Tick(ctx)
}

func routinePreviewLimit(limit int64) int {
	if limit <= 0 {
		return 5
	}
	if limit > 32 {
		return 32
	}
	return int(limit)
}

func routineNextFire(h *Host, revision store.RoutineRevision, now time.Time) (int64, error) {
	if revision.ScheduleKind == store.RoutineScheduleEvent {
		return 0, nil
	}
	next, ok, err := routineexec.NextAfter(revision.ScheduleKind, revision.Schedule, now.UTC())
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, errors.New("routine schedule has no future fire")
	}
	return next.UnixMilli(), nil
}

func routinePreview(revision store.RoutineRevision, now time.Time, limit int64) ([]store.RoutineFirePreview, error) {
	return routineexec.PreviewNext(revision.ScheduleKind, revision.Schedule, now.UTC(), routinePreviewLimit(limit))
}

func (h *Host) notifyRoutineService() {
	if h != nil && h.routineService != nil {
		h.routineService.Notify()
	}
}

func (h *Host) handleRoutineCommand(req protocol.Request) protocol.Response {
	response := emptyProtocolResponse(false)
	now := routineHostTime(h)
	nowMS := now.UnixMilli()
	ctx := h.requestContext()
	var err error
	switch req.Command {
	case "routine-create":
		if req.RoutineSpec == nil {
			err = errors.New("routine spec is required")
			break
		}
		var routine store.Routine
		var revision store.RoutineRevision
		routine, revision, err = h.store.CreateRoutine(ctx, req.Space, req.RequestID, *req.RoutineSpec, nowMS)
		if err == nil {
			response.Routine = &routine
			response.RoutineRevision = &revision
		}
	case "routine-revise":
		if req.RoutineSpec == nil {
			err = errors.New("routine spec is required")
			break
		}
		var routine store.Routine
		var revision store.RoutineRevision
		routine, revision, err = h.store.ReviseRoutine(ctx, req.Space, req.RequestID, req.RoutineID, req.TargetRevision, *req.RoutineSpec, nowMS)
		if err == nil {
			response.Routine = &routine
			response.RoutineRevision = &revision
		}
	case "routine-preview":
		limit := req.Limit
		if limit == 0 {
			limit = 5
		}
		if limit < 0 || limit > 32 {
			err = errors.New("routine preview limit must be between 1 and 32")
			break
		}
		var revision store.RoutineRevision
		if req.RoutineSpec != nil {
			revision = store.RoutineRevision{ScheduleKind: req.RoutineSpec.ScheduleKind, Schedule: req.RoutineSpec.Schedule}
			if revision.ScheduleKind == store.RoutineScheduleInterval && revision.Schedule.AnchorAt == 0 {
				revision.Schedule.AnchorAt = nowMS
			}
		} else {
			_, revision, err = h.store.InspectRoutine(ctx, req.Space, req.RoutineID)
		}
		if err == nil {
			if err = routineexec.ValidateSchedule(revision.ScheduleKind, revision.Schedule); err == nil {
				response.RoutinePreview, err = routinePreview(revision, now, limit)
			}
		}
	case "routine-enable":
		var revision store.RoutineRevision
		_, revision, err = h.store.InspectRoutine(ctx, req.Space, req.RoutineID)
		if err != nil {
			break
		}
		var next int64
		next, err = routineNextFire(h, revision, now)
		if err != nil {
			break
		}
		var routine store.Routine
		routine, err = h.store.EnableRoutine(ctx, req.Space, req.RoutineID, req.TargetRevision, next, nowMS)
		if err == nil {
			response.Routine = &routine
			response.RoutineRevision = &revision
			response.RoutinePreview, _ = routinePreview(revision, now, req.Limit)
		}
	case "routine-list":
		response.RoutineViews, err = h.store.ListRoutineViews(ctx, req.Space, req.IncludeDeleted)
	case "routine-inspect", "routine-history":
		var view store.RoutineView
		view, err = h.store.InspectRoutineView(ctx, req.Space, req.RoutineID)
		if err == nil {
			response.RoutineView = &view
		}
	case "routine-run-inspect":
		var detail store.RoutineRunDetail
		detail, err = h.store.InspectRoutineRunInSpace(ctx, req.Space, req.RunID)
		if err == nil {
			response.RoutineRun = &detail
		}
	case "routine-run-cancel":
		if h.routineService == nil {
			err = errors.New("routine service is not configured")
			break
		}
		if _, err = h.store.InspectRoutineRunInSpace(ctx, req.Space, req.RunID); err != nil {
			break
		}
		if err = h.routineService.CancelRun(ctx, req.RunID); err == nil {
			var detail store.RoutineRunDetail
			detail, err = h.store.InspectRoutineRunInSpace(ctx, req.Space, req.RunID)
			if err == nil {
				response.RoutineRun = &detail
			}
		}
	case "routine-run":
		if req.RequestID == "" {
			err = errors.New("manual routine run requires a stable request id")
			break
		}
		var planned store.PlannedOccurrence
		planned, err = h.store.PlanManualOccurrence(ctx, req.Space, req.RoutineID, req.RequestID, nowMS)
		if err != nil {
			break
		}
		var admitted bool
		_, admitted, err = h.routineService.AdmitOccurrence(ctx, planned.Occurrence.OccurrenceID)
		if err != nil {
			break
		}
		_ = admitted
		var occurrence store.RoutineOccurrence
		occurrence, err = h.store.InspectRoutineOccurrence(ctx, planned.Occurrence.OccurrenceID)
		if err == nil {
			response.RoutineOccurrence = &occurrence
			if occurrence.RunID != 0 {
				var detail store.RoutineRunDetail
				detail, err = h.store.InspectRoutineRun(ctx, occurrence.RunID)
				if err == nil {
					response.RoutineRun = &detail
				}
			}
		}
	case "routine-pause":
		var routine store.Routine
		routine, err = h.store.PauseRoutine(ctx, req.Space, req.RoutineID, req.TargetRevision, nowMS)
		if err == nil {
			response.Routine = &routine
		}
	case "routine-resume":
		var revision store.RoutineRevision
		_, revision, err = h.store.InspectRoutine(ctx, req.Space, req.RoutineID)
		if err != nil {
			break
		}
		var next int64
		next, err = routineNextFire(h, revision, now)
		if err != nil {
			break
		}
		var routine store.Routine
		routine, err = h.store.ResumeRoutine(ctx, req.Space, req.RoutineID, req.TargetRevision, next, nowMS)
		if err == nil {
			response.Routine = &routine
			response.RoutineRevision = &revision
			response.RoutinePreview, _ = routinePreview(revision, now, req.Limit)
		}
	case "routine-pause-all":
		response.PausedRoutines, err = h.store.PauseAllRoutines(ctx, req.Space, nowMS)
	case "routine-delete":
		var routine store.Routine
		routine, err = h.store.DeleteRoutine(ctx, req.Space, req.RoutineID, req.TargetRevision, nowMS)
		if err == nil {
			response.Routine = &routine
		}
	default:
		err = errors.New("unknown routine command")
	}
	if err != nil {
		response.Error = err.Error()
	} else {
		h.notifyRoutineService()
	}
	return response
}
