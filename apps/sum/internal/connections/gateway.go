package connections

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type Gateway struct {
	store    *store.Store
	custody  auth.Custody
	adapters map[string]Adapter
	now      func() time.Time
	mu       sync.Mutex
}

type InvokeInput struct {
	ConnectionID   string
	ActionID       string
	Input          jsontext.Value
	GrantID        string
	TaskID         int64
	AttemptID      int64
	RunID          int64
	StepID         int64
	IdempotencyKey string
	Capability     string
}

type InvokeResult struct {
	Intent   *store.ActionIntent
	Receipt  jsontext.Value
	Question *store.ProviderQuestion
}

func NewGateway(st *store.Store, custody auth.Custody, adapters map[string]Adapter, now func() time.Time) *Gateway {
	if now == nil {
		now = time.Now
	}
	return &Gateway{store: st, custody: custody, adapters: adapters, now: now}
}

func credentialFor(ctx context.Context, custody auth.Custody, connection store.Connection) (auth.Credential, error) {
	key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	state := custody.State(ctx, key)
	if state != auth.StateReady {
		return auth.Credential{}, fmt.Errorf("connection credential is %s", state)
	}
	record, err := custody.Get(ctx, key)
	if err != nil {
		return auth.Credential{}, errors.New("connection credential is unavailable")
	}
	return record.Credential, nil
}

func adapterFor(adapters map[string]Adapter, provider string) (Adapter, error) {
	adapter, ok := adapters[provider]
	if !ok || adapter == nil {
		return nil, fmt.Errorf("no typed adapter is configured for %s", provider)
	}
	return adapter, nil
}

func digestCanonical(actionID string, canonical jsontext.Value) string {
	sum := sha256.Sum256(append([]byte(actionID+"\x00"), canonical...))
	return hex.EncodeToString(sum[:])
}

func (g *Gateway) Invoke(ctx context.Context, input InvokeInput) (InvokeResult, error) {
	var result InvokeResult
	if g == nil || g.store == nil || g.custody == nil {
		return result, errors.New("typed gateway is not configured")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now().UnixMilli()
	connection, err := g.store.InspectConnection(ctx, input.ConnectionID)
	if err != nil {
		return result, err
	}
	adapter, err := adapterFor(g.adapters, connection.Provider)
	if err != nil {
		return result, err
	}
	canonical, target, _, err := adapter.ValidateInput(input.ActionID, input.Input)
	if err != nil {
		return result, err
	}
	grantID := input.GrantID
	taskID := input.TaskID
	attemptID := input.AttemptID
	runID := input.RunID
	stepID := input.StepID
	if input.Capability != "" {
		claims, claimsErr := ValidateCapability(ctx, g.store, g.custody, input.Capability, g.now())
		if claimsErr != nil {
			return result, claimsErr
		}
		if claims.ConnectionID != input.ConnectionID || claims.ActionID != input.ActionID {
			return result, errors.New("capability token does not match the requested connection action")
		}
		if !store.TargetScopeCovers(connection.Provider, claims.TargetScope, target) {
			return result, errors.New("capability token does not cover the concrete action target")
		}
		grantID = claims.GrantID
		taskID = claims.TaskID
		attemptID = claims.AttemptID
		runID = claims.RunID
		stepID = claims.StepID
	}
	connection, grant, err := g.store.AuthorizeConnectionAction(ctx, store.ActionAuthorization{ConnectionID: input.ConnectionID, ActionID: input.ActionID, TargetScope: target, GrantID: grantID, TaskID: taskID, AttemptID: attemptID, Now: now})
	if err != nil {
		return result, err
	}
	if err = adapter.EnforceScope(input.ActionID, grant.TargetScope, target); err != nil {
		return result, err
	}
	credential, err := credentialFor(ctx, g.custody, connection)
	if err != nil {
		return result, err
	}
	mutating := adapter.Mutating(input.ActionID)
	var intent store.ActionIntent
	if mutating {
		if input.IdempotencyKey == "" {
			return result, errors.New("mutating actions require an idempotency key")
		}
		var execute bool
		intent, execute, err = g.store.BeginActionIntent(ctx, store.ActionIntentInput{ConnectionID: input.ConnectionID, ActionID: input.ActionID, TargetScope: target, GrantID: grantID, TaskID: taskID, AttemptID: attemptID, RunID: runID, StepID: stepID, IdempotencyKey: input.IdempotencyKey, RequestDigest: digestCanonical(input.ActionID, canonical), Now: now})
		result.Intent = &intent
		if err != nil {
			return result, err
		}
		if !execute {
			result.Receipt = jsontext.Value(intent.ReceiptJSON)
			return result, nil
		}
	}
	executeRequest := ExecuteRequest{Connection: connection, ActionID: input.ActionID, Payload: canonical, Credential: credential}
	if mutating {
		executeRequest.IntentID = intent.ActionCallID
	}
	receipt, actionErr := adapter.Execute(ctx, executeRequest)
	if !mutating {
		if actionErr != nil {
			if actionErr.Question != nil {
				question, questionErr := g.raiseQuestion(ctx, connection, *actionErr.Question, taskID, runID, stepID, now)
				if questionErr == nil {
					result.Question = &question
				}
			}
			return result, errors.New(actionErr.Message)
		}
		result.Receipt = receipt.Clone()
		return result, nil
	}
	state := "confirmed"
	errorText := ""
	receiptText := ""
	if actionErr != nil {
		errorText = actionErr.Message
		switch actionErr.Kind {
		case "uncertain":
			state = "uncertain"
		case "provider_question":
			state = "failed"
		default:
			state = "failed"
		}
	} else {
		receiptText = receipt.String()
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	completed, completeErr := g.store.CompleteActionIntent(persistCtx, intent.ActionCallID, state, receiptText, errorText, g.now().UnixMilli())
	cancel()
	if completeErr != nil {
		return result, errors.Join(errors.New("action outcome persistence failed"), completeErr)
	}
	result.Intent = &completed
	if actionErr != nil {
		if actionErr.Question != nil {
			question, questionErr := g.raiseQuestion(ctx, connection, *actionErr.Question, taskID, runID, stepID, now)
			if questionErr == nil {
				result.Question = &question
			}
		}
		return result, errors.New(actionErr.Message)
	}
	result.Receipt = jsontext.Value(completed.ReceiptJSON).Clone()
	return result, nil
}

func (g *Gateway) raiseQuestion(ctx context.Context, connection store.Connection, input store.ProviderQuestionInput, taskID, runID, stepID, now int64) (store.ProviderQuestion, error) {
	input.ConnectionID = connection.ConnectionID
	input.OriginatingTaskID = taskID
	input.OriginatingRunID = runID
	input.OriginatingStepID = stepID
	if input.ExpiresAt == 0 {
		input.ExpiresAt = now + 10*time.Minute.Milliseconds()
	}
	question, _, err := g.store.RaiseProviderQuestion(ctx, input, now)
	return question, err
}

func (g *Gateway) ReconcileAction(ctx context.Context, actionCallID string) (store.ActionIntent, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	intent, err := g.store.InspectActionIntent(ctx, actionCallID)
	if err != nil {
		return intent, err
	}
	if intent.State != "uncertain" {
		return intent, errors.New("only an uncertain action intent can be reconciled")
	}
	connection, err := g.store.InspectConnection(ctx, intent.ConnectionID)
	if err != nil {
		return intent, err
	}
	if connection.AccountEpoch != intent.AccountEpoch {
		return intent, errors.New("uncertain action belongs to a replaced connection epoch")
	}
	adapter, err := adapterFor(g.adapters, connection.Provider)
	if err != nil {
		return intent, err
	}
	if _, _, err = g.store.AuthorizeConnectionAction(ctx, store.ActionAuthorization{ConnectionID: intent.ConnectionID, ActionID: intent.ActionID, TargetScope: intent.TargetScope, TaskID: intent.TaskID, AttemptID: intent.AttemptID, Now: g.now().UnixMilli()}); err != nil {
		return intent, err
	}
	credential, err := credentialFor(ctx, g.custody, connection)
	if err != nil {
		return intent, err
	}
	receipt, applied, reconcileErr := adapter.Reconcile(ctx, connection, intent, credential)
	if reconcileErr != nil {
		return intent, reconcileErr
	}
	state := "failed"
	errorText := "provider readback did not find the uncertain write"
	receiptText := ""
	if applied {
		state = "confirmed"
		errorText = ""
		receiptText = receipt.String()
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	completed, err := g.store.CompleteActionIntent(persistCtx, intent.ActionCallID, state, receiptText, errorText, g.now().UnixMilli())
	cancel()
	return completed, err
}
