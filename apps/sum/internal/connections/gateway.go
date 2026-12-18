package connections

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

type Gateway struct {
	store    *store.Store
	custody  auth.Custody
	adapters map[string]Adapter
	now      func() time.Time
}

type InvokeInput struct {
	ConnectionID               string
	ActionID                   string
	Input                      jsontext.Value
	GrantID                    string
	TaskID                     int64
	AttemptID                  int64
	RunID                      int64
	StepID                     int64
	IdempotencyKey             string
	Capability                 string
	ContinuationRef            string
	PriorCompletedStepReceipts jsontext.Value
	RequiredTargetScope        store.TargetScope
	SettlementQuestionID       string
}

type InvokeResult struct {
	Intent      *store.ActionIntent
	Receipt     jsontext.Value
	Question    *store.ProviderQuestion
	TargetScope store.TargetScope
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
		return auth.Credential{}, &ClassifiedError{Class: "auth_failure", Message: fmt.Sprintf("connection credential is %s", state)}
	}
	record, err := custody.Get(ctx, key)
	if err != nil {
		return auth.Credential{}, &ClassifiedError{Class: "auth_failure", Message: "connection credential is unavailable"}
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

func (g *Gateway) completeActionIntent(ctx context.Context, intent store.ActionIntent, state, receiptText, errorText string) (store.ActionIntent, error) {
	var completed store.ActionIntent
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		completed, err = g.store.CompleteActionIntent(persistCtx, intent.ActionCallID, intent.ConnectionID, intent.AccountEpoch, state, receiptText, errorText, g.now().UnixMilli())
		cancel()
		if err == nil || errors.Is(err, store.ErrActionCompletionSuperseded) {
			return completed, err
		}
		if attempt+1 < 3 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	return completed, err
}

func (g *Gateway) completeActionIntentWithProviderQuestion(ctx context.Context, intent store.ActionIntent, errorText string, questionInput store.ProviderQuestionInput) (store.ActionIntent, store.ProviderQuestion, error) {
	var completed store.ActionIntent
	var question store.ProviderQuestion
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		completed, question, err = g.store.CompleteActionIntentWithProviderQuestion(persistCtx, intent.ActionCallID, intent.ConnectionID, intent.AccountEpoch, errorText, questionInput, g.now().UnixMilli())
		cancel()
		if err == nil || errors.Is(err, store.ErrActionCompletionSuperseded) {
			return completed, question, err
		}
		if attempt+1 < 3 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	return completed, question, err
}

func (g *Gateway) raiseQuestionDurable(ctx context.Context, input store.ProviderQuestionInput) (store.ProviderQuestion, error) {
	var question store.ProviderQuestion
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		questionCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		question, _, err = g.store.RaiseProviderQuestion(questionCtx, input, g.now().UnixMilli())
		cancel()
		if err == nil {
			return question, nil
		}
		if attempt+1 < 3 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	return question, err
}

func prepareProviderQuestionInput(connection store.Connection, input store.ProviderQuestionInput, taskID, runID, stepID, now int64, continuationRef string, priorReceipts jsontext.Value) store.ProviderQuestionInput {
	input.ConnectionID = connection.ConnectionID
	input.OriginatingTaskID = taskID
	input.OriginatingRunID = runID
	input.OriginatingStepID = stepID
	if input.ExpiresAt == 0 {
		input.ExpiresAt = now + 10*time.Minute.Milliseconds()
	}
	if input.ContinuationRef == "" {
		input.ContinuationRef = continuationRef
	}
	if len(input.PriorCompletedStepReceipts) == 0 || input.PriorCompletedStepReceipts.String() == "[]" || input.PriorCompletedStepReceipts.String() == "null" {
		if len(priorReceipts) != 0 {
			input.PriorCompletedStepReceipts = priorReceipts.Clone()
		}
	}
	return input
}

func (g *Gateway) questionResult(ctx context.Context, result *InvokeResult, questionInput store.ProviderQuestionInput) error {
	question, err := g.raiseQuestionDurable(ctx, questionInput)
	if err != nil {
		return fmt.Errorf("provider question persistence failed: %w", err)
	}
	result.Question = &question
	return nil
}

func (g *Gateway) Invoke(ctx context.Context, input InvokeInput) (InvokeResult, error) {
	var result InvokeResult
	if g == nil || g.store == nil || g.custody == nil {
		return result, errors.New("typed gateway is not configured")
	}
	unlock := g.store.LockConnection(input.ConnectionID)
	defer unlock()
	nowTime := g.now()
	now := nowTime.UnixMilli()
	connection, err := g.store.InspectConnection(ctx, input.ConnectionID)
	if err != nil {
		return result, err
	}
	adapter, err := adapterFor(g.adapters, connection.Provider)
	if err != nil {
		return result, err
	}
	canonical, target, err := adapter.ValidateInput(input.ActionID, input.Input)
	if err != nil {
		return result, err
	}
	result.TargetScope = target
	if !store.ScopeEmpty(input.RequiredTargetScope) && !store.TargetScopeCovers(connection.Provider, input.RequiredTargetScope, target) {
		return result, errors.New("action target is outside the caller's exact routine binding")
	}
	grantID := input.GrantID
	taskID := input.TaskID
	attemptID := input.AttemptID
	runID := input.RunID
	stepID := input.StepID
	if input.Capability != "" {
		claims, claimsErr := ValidateCapability(ctx, g.store, g.custody, input.Capability, nowTime)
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
	input.RunID = runID
	input.StepID = stepID
	authorization := store.ActionAuthorization{ConnectionID: input.ConnectionID, ActionID: input.ActionID, TargetScope: target, GrantID: grantID, TaskID: taskID, AttemptID: attemptID, Now: now}
	connection, grant, err := g.store.AuthorizeConnectionAction(ctx, authorization)
	if err != nil {
		return result, &ClassifiedError{Class: "auth_failure", Message: err.Error()}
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
	connection, grant, err = g.store.AuthorizeConnectionAction(ctx, authorization)
	if err == nil {
		err = adapter.EnforceScope(input.ActionID, grant.TargetScope, target)
	}
	if err == nil {
		credential, err = credentialFor(ctx, g.custody, connection)
	}
	if err != nil {
		if mutating {
			failed, completeErr := g.completeActionIntent(ctx, intent, "failed", "", "action authorization changed before dispatch")
			if completeErr == nil || errors.Is(completeErr, store.ErrActionCompletionSuperseded) {
				result.Intent = &failed
			}
		}
		return result, err
	}
	executeRequest := ExecuteRequest{Connection: connection, ActionID: input.ActionID, Payload: canonical, Credential: credential, Now: nowTime}
	if mutating {
		executeRequest.IntentID = intent.ActionCallID
	}
	settlementQuestionID := input.SettlementQuestionID
	if settlementQuestionID == "" && mutating && intent.ProviderQuestionID != "" {
		// A reopened question-gated write always carries the verified proof of
		// its own exact question; the caller never has to reconstruct it.
		settlementQuestionID = intent.ProviderQuestionID
	}
	if settlementQuestionID != "" {
		input.SettlementQuestionID = settlementQuestionID
		proof, proofErr := g.verifiedSettlementProof(ctx, input, connection)
		if proofErr != nil {
			// Missing custody after a portable restore is unverifiable pre-dispatch
			// state, not evidence that the write failed. Leave the intent pending and
			// annotate the exact hold so the same invocation can re-enter after
			// evidence-bearing proof recovery; all other provenance violations remain
			// hard failures.
			proofClass, _, _, _ := ClassifyFailure(proofErr)
			if mutating && proofClass == store.RoutineRecoverySettlementProof {
				held, holdErr := g.store.MarkActionIntentSettlementProofHold(ctx, intent.ActionCallID, intent.ConnectionID, intent.AccountEpoch, proofErr.Error(), now)
				if holdErr == nil {
					result.Intent = &held
				}
			} else if mutating {
				failed, completeErr := g.completeActionIntent(ctx, intent, "failed", "", "settlement proof verification failed: "+proofErr.Error())
				if completeErr == nil || errors.Is(completeErr, store.ErrActionCompletionSuperseded) {
					result.Intent = &failed
				}
			}
			return result, proofErr
		}
		executeRequest.Settlement = proof
	}
	receipt, actionErr := adapter.Execute(ctx, executeRequest)
	if !mutating {
		if actionErr != nil {
			if actionErr.Question != nil {
				questionInput := prepareProviderQuestionInput(connection, *actionErr.Question, taskID, runID, stepID, now, input.ContinuationRef, input.PriorCompletedStepReceipts)
				if questionErr := g.questionResult(ctx, &result, questionInput); questionErr != nil {
					return result, errors.Join(classifiedFailure(actionErr), questionErr)
				}
			}
			return result, classifiedFailure(actionErr)
		}
		result.Receipt = receipt.Clone()
		return result, nil
	}
	if actionErr != nil && actionErr.Question != nil {
		questionInput := prepareProviderQuestionInput(connection, *actionErr.Question, taskID, runID, stepID, now, input.ContinuationRef, input.PriorCompletedStepReceipts)
		completed, question, completeErr := g.completeActionIntentWithProviderQuestion(ctx, intent, actionErr.Message, questionInput)
		if completed.ActionCallID != "" {
			result.Intent = &completed
		}
		if question.QuestionID != "" {
			result.Question = &question
		}
		if completeErr != nil {
			return result, errors.Join(classifiedFailure(actionErr), errors.New("provider-question action outcome persistence failed"), completeErr)
		}
		return result, classifiedFailure(actionErr)
	}
	state := "confirmed"
	errorText := ""
	receiptText := ""
	if actionErr != nil {
		errorText = actionErr.Message
		if actionErr.Kind == "uncertain" {
			state = "uncertain"
		} else {
			state = "failed"
		}
	} else {
		receiptText = receipt.String()
	}
	completed, completeErr := g.completeActionIntent(ctx, intent, state, receiptText, errorText)
	if completed.ActionCallID != "" {
		result.Intent = &completed
	}
	if completeErr != nil {
		if errors.Is(completeErr, store.ErrActionCompletionSuperseded) {
			message := "action outcome was superseded before persistence"
			if completed.ErrorText != "" {
				message = completed.ErrorText
			}
			if actionErr != nil {
				return result, errors.Join(classifiedFailure(actionErr), errors.New(message))
			}
			return result, errors.New(message)
		}
		return result, errors.Join(errors.New("action outcome persistence failed"), completeErr)
	}
	if actionErr != nil {
		return result, classifiedFailure(actionErr)
	}
	result.Receipt = jsontext.Value(completed.ReceiptJSON).Clone()
	return result, nil
}

// CredentialReady reports whether the exact connection credential is currently
// usable without performing any provider call.
func (g *Gateway) CredentialReady(ctx context.Context, connectionID string) (bool, error) {
	if g == nil || g.store == nil || g.custody == nil {
		return false, errors.New("typed gateway is not configured")
	}
	connection, err := g.store.InspectConnection(ctx, connectionID)
	if err != nil {
		return false, err
	}
	if connection.Status != store.ConnectionActive {
		return false, nil
	}
	key := auth.CredentialKey(connection.ConnectionID, connection.AccountEpoch)
	return g.custody.State(ctx, key) == auth.StateReady, nil
}

// activeSettlementProofSecrets enumerates live settlement-proof material for
// redaction only. A proof-carrying write can become uncertain after dispatch,
// so every journaled proof in the exact connection epoch must be ready before
// readback is attempted; a missing, substituted, or wrong-role record fails
// closed instead of letting raw provider evidence reach ReceiptJSON.
func (g *Gateway) activeSettlementProofSecrets(ctx context.Context, connectionID, accountEpoch string) ([]string, error) {
	rows, err := g.store.ListSettlementProofValidationRefs(ctx, connectionID, accountEpoch)
	if err != nil {
		return nil, err
	}
	secrets := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.ConnectionID != connectionID || row.AccountEpoch != accountEpoch || row.SettlementReceiptRef != row.DerivedRef() {
			return nil, errors.New("settlement proof reference does not match the exact journaled settlement identity")
		}
		if g.custody.State(ctx, row.SettlementReceiptRef) != auth.StateReady {
			return nil, errors.New("settlement proof custody needed for receipt redaction is unavailable")
		}
		record, getErr := g.custody.Get(ctx, row.SettlementReceiptRef)
		if getErr != nil {
			return nil, errors.New("settlement proof custody needed for receipt redaction is unreadable")
		}
		if record.Credential.TokenType != "settlement-proof" || record.Credential.AccessToken == "" {
			return nil, errors.New("settlement proof custody record has the wrong credential role")
		}
		secrets = append(secrets, record.Credential.AccessToken)
	}
	return secrets, nil
}

func (g *Gateway) ReconcileAction(ctx context.Context, actionCallID string) (store.ActionIntent, error) {
	intent, err := g.store.InspectActionIntent(ctx, actionCallID)
	if err != nil {
		return intent, err
	}
	unlock := g.store.LockConnection(intent.ConnectionID)
	defer unlock()
	intent, err = g.store.InspectActionIntent(ctx, actionCallID)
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
	if connection.Status != store.ConnectionActive {
		return intent, errors.New("uncertain action cannot reconcile while the connection is " + connection.Status)
	}
	adapter, err := adapterFor(g.adapters, connection.Provider)
	if err != nil {
		return intent, err
	}
	if intent.GrantID == "" {
		return intent, errors.New("uncertain action has no recorded authorization grant")
	}
	grant, err := g.store.InspectConnectionGrant(ctx, intent.GrantID)
	if err != nil {
		return intent, err
	}
	if grant.ConnectionID != intent.ConnectionID || grant.AccountEpoch != intent.AccountEpoch || grant.ActionID != intent.ActionID || !store.TargetScopeCovers(connection.Provider, grant.TargetScope, intent.TargetScope) {
		return intent, errors.New("uncertain action authorization provenance does not match its recorded grant")
	}
	credential, err := credentialFor(ctx, g.custody, connection)
	if err != nil {
		return intent, err
	}
	proofSecrets, err := g.activeSettlementProofSecrets(ctx, intent.ConnectionID, intent.AccountEpoch)
	if err != nil {
		return intent, err
	}
	reconciliation, reconcileErr := adapter.Reconcile(ctx, connection, intent, credential, proofSecrets...)
	if reconcileErr != nil {
		return intent, reconcileErr
	}
	state := reconciliation.State
	errorText := reconciliation.Reason
	receiptText := ""
	switch state {
	case ReconcileConfirmed:
		if reconciliation.Receipt != nil {
			receiptText = reconciliation.Receipt.String()
		}
		errorText = ""
	case ReconcileFailed:
		if errorText == "" {
			errorText = "provider readback verified the uncertain write was not applied"
		}
	case ReconcileUncertain:
		if errorText == "" {
			errorText = "provider readback could not verify whether the uncertain write was applied"
		}
	default:
		return intent, errors.New("adapter returned an invalid reconciliation state")
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	completed, err := g.store.ReconcileActionIntent(persistCtx, intent.ActionCallID, intent.ConnectionID, intent.AccountEpoch, state, receiptText, errorText, g.now().UnixMilli())
	cancel()
	return completed, err
}
