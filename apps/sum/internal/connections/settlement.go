package connections

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/store"
)

// SettlementRemoteKey is the deterministic provider-transmission idempotency
// key bound to the exact question identity and settled choice. Because it is
// derived rather than generated, a retransmission after restart reuses the
// exact key the provider already knows, and never carries a different
// decision under the same key.
func SettlementRemoteKey(questionID string, requestVersion int64, choice string) string {
	return fmt.Sprintf("sum-settle:%s:%d:%s", questionID, requestVersion, choice)
}

type QuestionSettlementInput struct {
	QuestionID        string
	ProviderRequestID string
	RequestVersion    int64
	Operation         string
	Choice            string
	SettledBy         string
	IdempotencyKey    string
}

// SettleProviderQuestion journals the operator's exact decision before any
// byte reaches the provider, then drives the remote settlement through the
// provider's own settlement path. The first winner transmits; every later
// drive reconciles with the provider first so a lost response is never
// blindly replayed. The returned question is the authoritative durable state.
func (g *Gateway) SettleProviderQuestion(ctx context.Context, input QuestionSettlementInput) (store.ProviderQuestion, error) {
	if g == nil || g.store == nil || g.custody == nil {
		return store.ProviderQuestion{}, errors.New("typed gateway is not configured")
	}
	remoteKey := SettlementRemoteKey(input.QuestionID, input.RequestVersion, input.Choice)
	question, drive, err := g.store.BeginQuestionSettlement(ctx, input.QuestionID, input.ProviderRequestID, input.RequestVersion, input.Operation, input.Choice, input.SettledBy, input.IdempotencyKey, remoteKey, g.now().UnixMilli())
	if err != nil {
		return question, err
	}
	unlock := g.store.LockConnection(question.ConnectionID)
	defer unlock()
	switch drive {
	case store.SettlementNone:
		return question, nil
	case store.SettlementTransmit:
		return g.transmitSettlement(ctx, question)
	default:
		return g.reconcileSettlement(ctx, question)
	}
}

func (g *Gateway) settlementDriveParts(ctx context.Context, question store.ProviderQuestion) (store.Connection, SettlementAdapter, error) {
	connection, err := g.store.InspectConnection(ctx, question.ConnectionID)
	if err != nil {
		return connection, nil, err
	}
	adapter, err := adapterFor(g.adapters, connection.Provider)
	if err != nil {
		return connection, nil, err
	}
	settler, ok := adapter.(SettlementAdapter)
	if !ok {
		return connection, nil, errors.New("provider " + connection.Provider + " has no remote question settlement path")
	}
	return connection, settler, nil
}

func (g *Gateway) noteSettlementError(ctx context.Context, question store.ProviderQuestion, message string) (store.ProviderQuestion, error) {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	noteErr := g.store.NoteQuestionSettlementError(persistCtx, question.QuestionID, question.SettlementRemoteKey, message, g.now().UnixMilli())
	cancel()
	fresh, inspectErr := g.store.InspectProviderQuestion(context.WithoutCancel(ctx), question.QuestionID)
	if inspectErr == nil {
		question = fresh
	}
	if noteErr != nil {
		return question, errors.Join(errors.New(message), errors.New("settlement error persistence failed"), noteErr)
	}
	return question, errors.New(message)
}

// transmitSettlement performs the one blind transmission the state machine
// permits: the first drive after the operator's decision was journaled, or a
// retransmission immediately after the provider verified it holds no
// settlement for the exact request identity.
func (g *Gateway) transmitSettlement(ctx context.Context, question store.ProviderQuestion) (store.ProviderQuestion, error) {
	connection, settler, err := g.settlementDriveParts(ctx, question)
	if err != nil {
		return g.noteSettlementError(ctx, question, err.Error())
	}
	credential, err := credentialFor(ctx, g.custody, connection)
	if err != nil {
		return g.noteSettlementError(ctx, question, err.Error())
	}
	outcome, actionErr := settler.SettleQuestion(ctx, SettleQuestionRequest{Connection: connection, Credential: credential, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: question.SettlementOperation, Choice: question.SettledChoice, ContinuationRef: question.ContinuationRef, IdempotencyKey: question.SettlementRemoteKey, Now: g.now()})
	if actionErr != nil {
		if actionErr.PreDispatch {
			return g.noteSettlementError(ctx, question, actionErr.Message)
		}
		if actionErr.Kind == "uncertain" {
			return g.uncertainSettlement(ctx, question, actionErr.Message)
		}
		if isDuplicateSettlementRejection(actionErr) {
			return g.reconcileSettlement(ctx, question)
		}
		return g.noteSettlementError(ctx, question, actionErr.Message)
	}
	return g.confirmSettlement(ctx, question, outcome)
}

func (g *Gateway) confirmSettlement(ctx context.Context, question store.ProviderQuestion, outcome SettlementOutcome) (store.ProviderQuestion, error) {
	var confirmed store.ProviderQuestion
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		confirmed, err = g.store.ConfirmQuestionSettlement(persistCtx, question.QuestionID, question.SettlementRemoteKey, outcome.Receipt, outcome.Token, g.now().UnixMilli())
		cancel()
		if err == nil {
			return confirmed, nil
		}
		if attempt+1 < 3 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	// The provider confirmed but the confirmation journal is unsafe. The
	// question must become uncertain rather than replay: reconciliation reads
	// the provider's own settlement state and converges without retransmission.
	if uncertain, markErr := g.uncertainSettlement(ctx, question, "settlement confirmation journal failed after the provider confirmed"); markErr == nil {
		return uncertain, errors.Join(errors.New("settlement confirmation persistence failed"), err)
	}
	return question, errors.Join(errors.New("settlement confirmation persistence failed"), err)
}

func (g *Gateway) uncertainSettlement(ctx context.Context, question store.ProviderQuestion, message string) (store.ProviderQuestion, error) {
	var marked store.ProviderQuestion
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		marked, err = g.store.MarkQuestionSettlementUncertain(persistCtx, question.QuestionID, question.SettlementRemoteKey, message, g.now().UnixMilli())
		cancel()
		if err == nil {
			return marked, errors.New(message)
		}
		if attempt+1 < 3 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	return question, errors.Join(errors.New(message), errors.New("uncertain settlement persistence failed"), err)
}

// reconcileSettlement resolves an in-flight settlement against the provider's
// own truth. A verified matching settlement is journaled as confirmed; a
// verified absent settlement makes retransmission safe; a mismatch or an
// unreadable provider state never produces progress.
func (g *Gateway) reconcileSettlement(ctx context.Context, question store.ProviderQuestion) (store.ProviderQuestion, error) {
	connection, settler, err := g.settlementDriveParts(ctx, question)
	if err != nil {
		return g.noteSettlementError(ctx, question, err.Error())
	}
	credential, err := credentialFor(ctx, g.custody, connection)
	if err != nil {
		return g.noteSettlementError(ctx, question, err.Error())
	}
	status, actionErr := settler.InspectSettlement(ctx, connection, question.ProviderRequestID, question.ProviderRequestVersion, credential, g.now())
	if actionErr != nil {
		if question.State == "uncertain" {
			fresh, inspectErr := g.store.InspectProviderQuestion(context.WithoutCancel(ctx), question.QuestionID)
			if inspectErr == nil {
				question = fresh
			}
			return question, errors.New("settlement reconciliation could not read the provider: " + actionErr.Message)
		}
		return g.noteSettlementError(ctx, question, "settlement reconciliation could not read the provider: "+actionErr.Message)
	}
	if !status.Settled {
		return g.transmitSettlement(ctx, question)
	}
	if status.Choice != question.SettledChoice {
		return g.uncertainSettlement(ctx, question, "provider settlement choice does not match the journaled exact choice")
	}
	if status.Token == "" {
		return g.uncertainSettlement(ctx, question, "provider settlement readback carried no continuation token")
	}
	receipt, marshalErr := json.Marshal(map[string]any{"reconciled": true, "request_id": question.ProviderRequestID, "version": question.ProviderRequestVersion, "choice": status.Choice, "receipt_token": status.Token})
	if marshalErr != nil {
		return question, marshalErr
	}
	return g.confirmSettlement(ctx, question, SettlementOutcome{Receipt: jsontext.Value(receipt), Token: status.Token, Choice: status.Choice})
}

// ReconcileQuestionSettlement is the operator and recovery entry point for
// questions whose remote settlement is unresolved. It never transmits before
// reading the provider's own settlement state.
func (g *Gateway) ReconcileQuestionSettlement(ctx context.Context, questionID string) (store.ProviderQuestion, error) {
	if g == nil || g.store == nil || g.custody == nil {
		return store.ProviderQuestion{}, errors.New("typed gateway is not configured")
	}
	question, err := g.store.InspectProviderQuestion(ctx, questionID)
	if err != nil {
		return question, err
	}
	if question.State != "settling" && question.State != "uncertain" {
		return question, nil
	}
	unlock := g.store.LockConnection(question.ConnectionID)
	defer unlock()
	fresh, err := g.store.InspectProviderQuestion(ctx, questionID)
	if err != nil {
		return fresh, err
	}
	if fresh.State != "settling" && fresh.State != "uncertain" {
		return fresh, nil
	}
	return g.reconcileSettlement(ctx, fresh)
}

// RecoverQuestionSettlements reconciles every journaled but unconfirmed remote
// settlement, in exact question order. It is the restart recovery drive and
// never transmits blindly.
func (g *Gateway) RecoverQuestionSettlements(ctx context.Context) ([]store.ProviderQuestion, error) {
	drives, err := g.store.ListSettlementDrives(ctx)
	if err != nil {
		return nil, err
	}
	settled := make([]store.ProviderQuestion, 0, len(drives))
	for _, question := range drives {
		reconciled, reconcileErr := g.ReconcileQuestionSettlement(ctx, question.QuestionID)
		settled = append(settled, reconciled)
		if reconcileErr != nil && errors.Is(reconcileErr, context.Canceled) {
			return settled, reconcileErr
		}
	}
	return settled, nil
}

func isDuplicateSettlementRejection(actionErr *ActionError) bool {
	return actionErr != nil && actionErr.Kind == "duplicate_settlement"
}

// settlementProofFor loads the exact verified settlement evidence for a
// question-gated action retry. The proof is only ever built from a remotely
// confirmed settlement journal; anything else yields no proof at all.
func settlementProofFor(question store.ProviderQuestion) *SettlementProof {
	if question.State != "allowed" || question.SettlementReceiptToken == "" {
		return nil
	}
	return &SettlementProof{RequestID: question.ProviderRequestID, Version: question.ProviderRequestVersion, Choice: question.SettledChoice, Token: question.SettlementReceiptToken}
}

// verifiedSettlementProof loads the exact settlement question a resumed
// action carries and proves it is the remotely confirmed settlement for this
// exact connection, run, and step before any evidence reaches the wire.
func (g *Gateway) verifiedSettlementProof(ctx context.Context, input InvokeInput, connection store.Connection) (*SettlementProof, error) {
	question, err := g.store.InspectProviderQuestion(ctx, input.SettlementQuestionID)
	if err != nil {
		return nil, errors.New("settlement question for the resumed action is unavailable")
	}
	if question.ConnectionID != connection.ConnectionID || question.AccountEpoch != connection.AccountEpoch {
		return nil, errors.New("settlement question does not belong to the exact resumed connection identity")
	}
	if input.RunID != 0 && question.OriginatingRunID != input.RunID {
		return nil, errors.New("settlement question does not belong to the exact resumed run")
	}
	if input.StepID != 0 && question.OriginatingStepID != input.StepID {
		return nil, errors.New("settlement question does not belong to the exact resumed step")
	}
	proof := settlementProofFor(question)
	if proof == nil {
		return nil, errors.New("settlement question is not remotely confirmed")
	}
	return proof, nil
}
