package routines

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type SynthesisRequest struct {
	RunID          int64
	StepIndex      int64
	RoutineID      string
	Space          string
	StepID         string
	Prompt         string
	MaxOutputBytes int64
}

type Synthesizer interface {
	Synthesize(context.Context, SynthesisRequest) (string, error)
}

type Service struct {
	store       *store.Store
	gateway     *connections.Gateway
	synthesizer Synthesizer
	now         func() time.Time
	ctx         context.Context
	wake        chan struct{}
	mu          sync.Mutex
	active      map[int64]bool
	runErrors   map[int64]string
	wg          sync.WaitGroup
}

func NewService(ctx context.Context, st *store.Store, gateway *connections.Gateway, synthesizer Synthesizer, now func() time.Time) *Service {
	if ctx == nil {
		ctx = context.Background()
	}
	if now == nil {
		now = time.Now
	}
	return &Service{store: st, gateway: gateway, synthesizer: synthesizer, now: now, ctx: ctx, wake: make(chan struct{}, 1), active: make(map[int64]bool), runErrors: make(map[int64]string)}
}

func (s *Service) Signals() <-chan struct{} { return s.wake }

func (s *Service) Notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) RunError(runID int64) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runErrors[runID]
}

func (s *Service) setRunError(runID int64, err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	s.runErrors[runID] = err.Error()
	s.mu.Unlock()
}

func (s *Service) Tick(ctx context.Context) error {
	if ctx == nil {
		ctx = s.ctx
	}
	now := s.now().UTC()
	nowMS := now.UnixMilli()
	var errs []error
	due, err := s.store.ListDueRoutines(ctx, nowMS, 200)
	if err != nil {
		return err
	}
	for _, item := range due {
		elapsed, next, hasNext, scheduleErr := ElapsedAndNext(item.Revision.ScheduleKind, item.Revision.Schedule, time.UnixMilli(item.Routine.NextFireAt).UTC(), now)
		if scheduleErr != nil {
			errs = append(errs, fmt.Errorf("routine %s schedule: %w", item.Routine.RoutineID, scheduleErr))
			continue
		}
		if elapsed == 0 {
			continue
		}
		nextMS := int64(0)
		if hasNext {
			nextMS = next.UnixMilli()
		}
		missed := elapsed - 1
		if missed < 0 {
			missed = 0
		}
		_, planErr := s.store.PlanScheduledOccurrence(ctx, store.ScheduledOccurrencePlan{RoutineID: item.Routine.RoutineID, Revision: item.Routine.CurrentRevision, DueAt: item.Routine.NextFireAt, Now: nowMS, MissedCount: missed, NextFireAt: nextMS})
		if planErr != nil {
			errs = append(errs, fmt.Errorf("routine %s occurrence planning: %w", item.Routine.RoutineID, planErr))
		}
	}
	if revalidateErr := s.store.RevalidateProviderQuestions(ctx, nowMS); revalidateErr != nil {
		errs = append(errs, revalidateErr)
	}
	if admitErr := s.AdmitPending(ctx, 200); admitErr != nil {
		errs = append(errs, admitErr)
	}
	runs, err := s.store.ListRunnableRoutineRuns(ctx, 200)
	if err != nil {
		errs = append(errs, err)
	} else {
		for _, run := range runs {
			s.StartRun(run.RunID)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) AdmitPending(ctx context.Context, limit int64) error {
	deliveries, err := s.store.ListPendingRoutineDeliveries(ctx, limit)
	if err != nil {
		return err
	}
	var errs []error
	for _, delivery := range deliveries {
		_, _, admitErr := s.AdmitOccurrence(ctx, delivery.OccurrenceID)
		if admitErr != nil {
			errs = append(errs, fmt.Errorf("occurrence %s admission: %w", delivery.OccurrenceID, admitErr))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) AdmitOccurrence(ctx context.Context, occurrenceID string) (store.RoutineRun, bool, error) {
	run, admitted, err := s.store.AdmitRoutineOccurrence(ctx, occurrenceID, s.now().UnixMilli())
	if err == nil && admitted {
		s.StartRun(run.RunID)
	}
	return run, admitted, err
}

func (s *Service) StartRun(runID int64) bool {
	if runID <= 0 {
		return false
	}
	s.mu.Lock()
	if s.active[runID] {
		s.mu.Unlock()
		return false
	}
	s.active[runID] = true
	s.wg.Add(1)
	s.mu.Unlock()
	go s.runWorker(runID)
	return true
}

func (s *Service) runWorker(runID int64) {
	defer func() {
		s.mu.Lock()
		delete(s.active, runID)
		s.mu.Unlock()
		s.wg.Done()
		s.Notify()
	}()
	if err := s.executeRun(s.ctx, runID); err != nil {
		s.setRunError(runID, err)
	}
	if s.ctx.Err() == nil {
		if err := s.AdmitPending(s.ctx, 20); err != nil {
			s.setRunError(runID, err)
		}
	}
}

func (s *Service) CancelRun(ctx context.Context, runID int64) error {
	if s == nil || s.store == nil {
		return errors.New("routine service is not configured")
	}
	if _, err := s.store.CancelRoutineRun(ctx, runID, s.now().UnixMilli()); err != nil {
		return err
	}
	return s.AdmitPending(ctx, 20)
}

func finalRunState(state string) bool {
	return state == store.RoutineRunCompleted || state == store.RoutineRunFailed || state == store.RoutineRunCancelled
}

func persistentOperation(ctx context.Context, operation func(context.Context) error) error {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return operation(persistCtx)
}

func (s *Service) executeRun(ctx context.Context, runID int64) error {
	for {
		detail, err := s.store.InspectRoutineRun(ctx, runID)
		if err != nil {
			return err
		}
		if finalRunState(detail.Run.State) {
			return nil
		}
		switch detail.Run.State {
		case store.RoutineRunWaitingRecovery:
			recovered, recoverErr := s.resumeRecoveredStep(ctx, detail)
			if recoverErr != nil {
				return s.failRun(ctx, detail, detail.Run.CurrentStepIndex, recoverErr.Error())
			}
			if !recovered {
				return nil
			}
			continue
		case store.RoutineRunWaitingQuestion:
			resume, resumeErr := s.resumeAllowedQuestion(ctx, detail)
			if resumeErr != nil {
				return resumeErr
			}
			if !resume {
				return nil
			}
			continue
		case store.RoutineRunRunning:
		default:
			return fmt.Errorf("routine run %d is in unsupported state %s", runID, detail.Run.State)
		}
		if len(detail.Steps) != len(detail.Revision.Steps) {
			return s.failRun(ctx, detail, -1, "routine revision step journal is incomplete")
		}
		completedOutputs := make(map[string]jsontext.Value, len(detail.Steps))
		for index, spec := range detail.Revision.Steps {
			journal := detail.Steps[index]
			if journal.StepID != spec.StepID || journal.Kind != spec.Kind {
				return s.failRun(ctx, detail, int64(index), "routine step journal does not match its immutable revision")
			}
			switch journal.State {
			case store.RoutineStepCompleted:
				completedOutputs[journal.StepID] = journal.Output.Clone()
			case store.RoutineStepPending:
				outcome, stepErr := s.executeStep(ctx, detail, int64(index), completedOutputs)
				if stepErr != nil {
					return s.failRun(ctx, detail, int64(index), stepErr.Error())
				}
				if outcome == stepWaiting {
					return nil
				}
				if outcome != stepCompleted {
					return fmt.Errorf("routine step %s returned an unknown outcome", journal.StepID)
				}
				fresh, inspectErr := s.store.InspectRoutineRun(ctx, runID)
				if inspectErr != nil {
					return inspectErr
				}
				completedOutputs[journal.StepID] = fresh.Steps[index].Output.Clone()
				detail = fresh
			case store.RoutineStepWaitingQuestion, store.RoutineStepUncertain:
				return nil
			case store.RoutineStepFailed:
				return s.failRun(ctx, detail, int64(index), journal.ErrorText)
			default:
				return s.failRun(ctx, detail, int64(index), "routine step journal state is unknown")
			}
		}
		markdown, err := finalMarkdown(detail)
		if err != nil {
			return s.failRun(ctx, detail, -1, err.Error())
		}
		return s.finishRun(ctx, detail, store.RoutineRunCompleted, markdown, "")
	}
}

type stepOutcome int

const (
	stepCompleted stepOutcome = iota
	stepWaiting
)

func (s *Service) resumeAllowedQuestion(ctx context.Context, detail store.RoutineRunDetail) (bool, error) {
	questionID := detail.Run.PendingQuestionID
	if questionID == "" {
		return false, nil
	}
	question, err := s.store.InspectProviderQuestion(ctx, questionID)
	if err != nil {
		return false, err
	}
	if question.State != "allowed" {
		return false, nil
	}
	stepIndex := int64(-1)
	for index, step := range detail.Steps {
		if step.State == store.RoutineStepWaitingQuestion {
			stepIndex = int64(index)
			break
		}
	}
	if stepIndex < 0 {
		return false, errors.New("waiting routine run has no waiting step")
	}
	if err = persistentOperation(ctx, func(storeCtx context.Context) error {
		return s.store.ResumeRoutineStepAfterQuestion(storeCtx, detail.Run.RunID, stepIndex, questionID, s.now().UnixMilli())
	}); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) resumeRecoveredStep(ctx context.Context, detail store.RoutineRunDetail) (bool, error) {
	for index, step := range detail.Steps {
		if step.State != store.RoutineStepUncertain {
			continue
		}
		if step.ActionCallID == "" {
			return false, errors.New("uncertain routine step has no exact action identity")
		}
		intent, err := s.store.InspectActionIntent(ctx, step.ActionCallID)
		if err != nil {
			return false, err
		}
		switch intent.State {
		case "uncertain":
			return false, nil
		case "confirmed":
			receipt := jsontext.Value(intent.ReceiptJSON)
			if len(receipt) == 0 {
				receipt = jsontext.Value(`{}`)
			}
			if !receipt.IsValid() {
				return false, errors.New("confirmed uncertain write has invalid receipt JSON")
			}
			if int64(len(receipt)) > detail.Revision.SpendPolicy.MaxOutputBytes {
				return false, errors.New("recovered write receipt exceeds the spend policy output bound")
			}
			if err = persistentOperation(ctx, func(storeCtx context.Context) error {
				return s.store.CompleteRecoveredRoutineStep(storeCtx, detail.Run.RunID, int64(index), step.ActionCallID, receipt, receipt, s.now().UnixMilli())
			}); err != nil {
				return false, err
			}
			return true, nil
		case "failed":
			if intent.ErrorText != "" {
				return false, errors.New(intent.ErrorText)
			}
			return false, errors.New("reconciled uncertain write failed")
		default:
			return false, errors.New("uncertain write is not yet reconciled")
		}
	}
	return false, errors.New("waiting recovery run has no uncertain step")
}

func (s *Service) executeStep(ctx context.Context, detail store.RoutineRunDetail, stepIndex int64, completedOutputs map[string]jsontext.Value) (stepOutcome, error) {
	spec := detail.Revision.Steps[stepIndex]
	journal := detail.Steps[stepIndex]
	data := runTemplateData(detail, completedOutputs)
	switch spec.Kind {
	case store.RoutineStepFormat:
		text, err := renderTemplate(spec.Template, data)
		if err != nil {
			return stepWaiting, err
		}
		if strings.TrimSpace(text) == "" {
			return stepWaiting, errors.New("routine format output is empty")
		}
		if int64(len(text)) > detail.Revision.SpendPolicy.MaxOutputBytes {
			return stepWaiting, errors.New("routine format output exceeds the spend policy output bound")
		}
		output, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			return stepWaiting, err
		}
		if err = persistentOperation(ctx, func(storeCtx context.Context) error {
			return s.store.CompleteRoutineStep(storeCtx, detail.Run.RunID, stepIndex, jsontext.Value(output), jsontext.Value(`{}`), "", s.now().UnixMilli())
		}); err != nil {
			return stepWaiting, err
		}
		return stepCompleted, nil
	case store.RoutineStepEngineSynthesize:
		if s.synthesizer == nil {
			return stepWaiting, errors.New("routine engine synthesis has no configured structured engine")
		}
		prompt, err := renderTemplate(spec.Template, data)
		if err != nil {
			return stepWaiting, err
		}
		text, err := s.synthesizer.Synthesize(ctx, SynthesisRequest{RunID: detail.Run.RunID, StepIndex: stepIndex, RoutineID: detail.Run.RoutineID, Space: detail.Routine.Space, StepID: spec.StepID, Prompt: prompt, MaxOutputBytes: detail.Revision.SpendPolicy.MaxOutputBytes})
		if err != nil {
			return stepWaiting, err
		}
		if strings.TrimSpace(text) == "" {
			return stepWaiting, errors.New("routine engine synthesis returned empty text")
		}
		if int64(len(text)) > detail.Revision.SpendPolicy.MaxOutputBytes {
			return stepWaiting, errors.New("routine engine synthesis exceeds the spend policy output bound")
		}
		output, err := json.Marshal(map[string]string{"text": text})
		if err != nil {
			return stepWaiting, err
		}
		if err = persistentOperation(ctx, func(storeCtx context.Context) error {
			return s.store.CompleteRoutineStep(storeCtx, detail.Run.RunID, stepIndex, jsontext.Value(output), jsontext.Value(`{}`), "", s.now().UnixMilli())
		}); err != nil {
			return stepWaiting, err
		}
		return stepCompleted, nil
	case store.RoutineStepGatewayCall:
		return s.executeGatewayStep(ctx, detail, stepIndex, journal, data)
	default:
		return stepWaiting, errors.New("unknown routine step kind")
	}
}

func stepBinding(revision store.RoutineRevision, step store.RoutineStepSpec) (store.RoutineConnectionBinding, error) {
	for _, binding := range revision.PermittedConnections {
		if binding.ConnectionID == step.ConnectionID && binding.ActionID == step.ActionID {
			return binding, nil
		}
	}
	return store.RoutineConnectionBinding{}, errors.New("gateway step lacks its exact routine connection binding")
}

func priorStepReceipts(detail store.RoutineRunDetail, before int64) jsontext.Value {
	receipts := make([]any, 0)
	for index, step := range detail.Steps {
		if int64(index) >= before {
			break
		}
		if step.State != store.RoutineStepCompleted {
			continue
		}
		receipts = append(receipts, map[string]any{"step_id": step.StepID, "output": decodeJSONValue(step.Output), "receipt": decodeJSONValue(step.Receipt)})
	}
	encoded, err := json.Marshal(receipts)
	if err != nil {
		return jsontext.Value(`[]`)
	}
	return jsontext.Value(encoded)
}

func (s *Service) executeGatewayStep(ctx context.Context, detail store.RoutineRunDetail, stepIndex int64, journal store.RoutineStep, data map[string]any) (stepOutcome, error) {
	spec := detail.Revision.Steps[stepIndex]
	binding, err := stepBinding(detail.Revision, spec)
	if err != nil {
		return stepWaiting, err
	}
	if err = s.store.ValidateRoutineBindings(ctx, detail.Revision, s.now().UnixMilli()); err != nil {
		return stepWaiting, err
	}
	input, err := renderJSONInput(spec.Input, data)
	if err != nil {
		return stepWaiting, err
	}
	idempotencyKey := journal.IdempotencyKey
	if idempotencyKey == "" {
		idempotencyKey = fmt.Sprintf("routine:%d:step:%s", detail.Run.RunID, spec.StepID)
	}
	if err = persistentOperation(ctx, func(storeCtx context.Context) error {
		return s.store.MarkRoutineStepDispatched(storeCtx, detail.Run.RunID, stepIndex, idempotencyKey, s.now().UnixMilli())
	}); err != nil {
		return stepWaiting, err
	}
	continuationRef := fmt.Sprintf("routine:%s:run:%d:step:%d", detail.Run.RoutineID, detail.Run.RunID, stepIndex)
	result, invokeErr := s.gateway.Invoke(ctx, connections.InvokeInput{ConnectionID: spec.ConnectionID, ActionID: spec.ActionID, Input: input, GrantID: binding.GrantID, TaskID: detail.Run.TaskID, RunID: detail.Run.RunID, StepID: stepIndex, IdempotencyKey: idempotencyKey, ContinuationRef: continuationRef, PriorCompletedStepReceipts: priorStepReceipts(detail, stepIndex), RequiredTargetScope: binding.TargetScope})
	actionCallID := ""
	if result.Intent != nil {
		actionCallID = result.Intent.ActionCallID
		if actionCallID != "" {
			if recordErr := persistentOperation(ctx, func(storeCtx context.Context) error {
				return s.store.RecordRoutineStepAction(storeCtx, detail.Run.RunID, stepIndex, actionCallID, s.now().UnixMilli())
			}); recordErr != nil {
				return stepWaiting, recordErr
			}
		}
	}
	if result.Question != nil {
		if err = persistentOperation(ctx, func(storeCtx context.Context) error {
			return s.store.SetRoutineStepWaitingQuestion(storeCtx, detail.Run.RunID, stepIndex, result.Question.QuestionID, actionCallID, s.now().UnixMilli())
		}); err != nil {
			return stepWaiting, err
		}
		return stepWaiting, nil
	}
	if invokeErr != nil {
		intent := result.Intent
		if intent == nil {
			found, findErr := s.store.FindActionIntent(ctx, binding.ConnectionID, binding.AccountEpoch, idempotencyKey)
			if findErr == nil {
				intent = &found
			}
		}
		if intent != nil {
			if intent.State == "uncertain" {
				if err = persistentOperation(ctx, func(storeCtx context.Context) error {
					return s.store.SetRoutineStepUncertain(storeCtx, detail.Run.RunID, stepIndex, intent.ActionCallID, invokeErr.Error(), s.now().UnixMilli())
				}); err != nil {
					return stepWaiting, err
				}
				return stepWaiting, nil
			}
			if intent.State == "confirmed" {
				return s.completeGatewayStep(ctx, detail, stepIndex, jsontext.Value(intent.ReceiptJSON), jsontext.Value(intent.ReceiptJSON), intent.ActionCallID)
			}
			if intent.State == "failed" && intent.ProviderQuestionID != "" {
				question, questionErr := s.store.InspectProviderQuestion(ctx, intent.ProviderQuestionID)
				if questionErr == nil && (question.State == "pending" || question.State == "declined") {
					if err = persistentOperation(ctx, func(storeCtx context.Context) error {
						return s.store.SetRoutineStepWaitingQuestion(storeCtx, detail.Run.RunID, stepIndex, question.QuestionID, intent.ActionCallID, s.now().UnixMilli())
					}); err != nil {
						return stepWaiting, err
					}
					return stepWaiting, nil
				}
			}
		}
		return stepWaiting, invokeErr
	}
	return s.completeGatewayStep(ctx, detail, stepIndex, result.Receipt, result.Receipt, actionCallID)
}

func (s *Service) completeGatewayStep(ctx context.Context, detail store.RoutineRunDetail, stepIndex int64, output, receipt jsontext.Value, actionCallID string) (stepOutcome, error) {
	if len(output) == 0 {
		output = jsontext.Value(`{}`)
	}
	if len(receipt) == 0 {
		receipt = jsontext.Value(`{}`)
	}
	if int64(len(output)) > detail.Revision.SpendPolicy.MaxOutputBytes {
		return stepWaiting, errors.New("routine gateway output exceeds the spend policy output bound")
	}
	if err := persistentOperation(ctx, func(storeCtx context.Context) error {
		return s.store.CompleteRoutineStep(storeCtx, detail.Run.RunID, stepIndex, output, receipt, actionCallID, s.now().UnixMilli())
	}); err != nil {
		return stepWaiting, err
	}
	return stepCompleted, nil
}

func finalMarkdown(detail store.RoutineRunDetail) (string, error) {
	if len(detail.Steps) == 0 {
		return "", errors.New("completed routine has no steps")
	}
	for index := len(detail.Steps) - 1; index >= 0; index-- {
		var object map[string]any
		if err := json.Unmarshal(detail.Steps[index].Output, &object); err == nil {
			if text, ok := object["text"].(string); ok && strings.TrimSpace(text) != "" {
				return text, nil
			}
		}
	}
	last := detail.Steps[len(detail.Steps)-1]
	text := strings.TrimSpace(last.Output.String())
	if text == "" || text == "{}" {
		return "", errors.New("completed routine final step produced no markdown")
	}
	return text, nil
}

func (s *Service) finishRun(ctx context.Context, detail store.RoutineRunDetail, state, markdown, errorText string) error {
	return persistentOperation(ctx, func(storeCtx context.Context) error {
		return s.store.FinishRoutineRun(storeCtx, detail.Run.RunID, state, markdown, errorText, s.now().UnixMilli())
	})
}

func (s *Service) failRun(ctx context.Context, detail store.RoutineRunDetail, stepIndex int64, errorText string) error {
	if errorText == "" {
		errorText = "routine execution failed"
	}
	return persistentOperation(ctx, func(storeCtx context.Context) error {
		return s.store.FailRoutineRun(storeCtx, detail.Run.RunID, stepIndex, errorText, s.now().UnixMilli())
	})
}
