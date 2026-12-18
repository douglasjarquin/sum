package connections

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"

	"github.com/douglasjarquin/sum/apps/sum/internal/connections/auth"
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

// settlementMaxDriveDepth bounds the number of network drives in one settlement
// reconciliation chain. It permits the necessary POST -> duplicate readback ->
// verified retransmission shape while making a contradictory provider finite.
const settlementMaxDriveDepth = 2

// SettleProviderQuestion journals the operator's exact decision before any
// byte reaches the provider, then drives the remote settlement through the
// provider's own settlement path. The begin and the drive are serialized under
// the connection lock, so a replacement, pause, removal, or matching answer
// cannot interleave between the local journal and the first transmission.
func (g *Gateway) SettleProviderQuestion(ctx context.Context, input QuestionSettlementInput) (store.ProviderQuestion, error) {
	if g == nil || g.store == nil || g.custody == nil {
		return store.ProviderQuestion{}, errors.New("typed gateway is not configured")
	}
	initial, err := g.store.InspectProviderQuestion(ctx, input.QuestionID)
	if err != nil {
		return initial, err
	}
	unlock := g.store.LockConnection(initial.ConnectionID)
	defer unlock()
	remoteKey := SettlementRemoteKey(input.QuestionID, input.RequestVersion, input.Choice)
	question, drive, err := g.store.BeginQuestionSettlement(ctx, input.QuestionID, input.ProviderRequestID, input.RequestVersion, input.Operation, input.Choice, input.SettledBy, input.IdempotencyKey, remoteKey, g.now().UnixMilli())
	if err != nil {
		return question, err
	}
	switch drive {
	case store.SettlementNone:
		return question, nil
	case store.SettlementTransmit:
		return g.transmitSettlement(ctx, question, 0)
	default:
		return g.reconcileSettlement(ctx, question, 0)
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

type settlementDriveValidation struct {
	question   store.ProviderQuestion
	connection store.Connection
	settler    SettlementAdapter
	terminal   bool
}

// validateSettlementDrive reloads the exact row while the connection lock is
// held and proves that the journaled decision still belongs to the current
// connection epoch, carries the same remote key and idempotency key, is in an
// unresolved state, and has not crossed its provider deadline. Terminal rows
// are skipped rather than driven.
func (g *Gateway) validateSettlementDrive(ctx context.Context, question store.ProviderQuestion) (settlementDriveValidation, error) {
	validation := settlementDriveValidation{question: question}
	fresh, err := g.store.InspectProviderQuestion(ctx, question.QuestionID)
	if err != nil {
		return validation, err
	}
	validation.question = fresh
	switch fresh.State {
	case "allowed", "declined", "invalidated", "expired":
		validation.terminal = true
		return validation, nil
	case "settling", "uncertain":
	default:
		validation.terminal = true
		return validation, nil
	}
	if fresh.SettlementRemoteKey != question.SettlementRemoteKey || fresh.SettlementIdempotencyKey != question.SettlementIdempotencyKey || fresh.SettlementOperation != question.SettlementOperation || fresh.SettledChoice != question.SettledChoice {
		return validation, errors.New("settlement journal changed before remote transmission")
	}
	now := g.now().UnixMilli()
	if fresh.ExpiresAt != 0 && fresh.ExpiresAt <= now {
		expired, expireErr := g.store.ExpireQuestionSettlement(ctx, fresh.QuestionID, fresh.SettlementRemoteKey, now)
		if expireErr != nil {
			return validation, expireErr
		}
		validation.question = expired
		validation.terminal = true
		return validation, nil
	}
	connection, settler, err := g.settlementDriveParts(ctx, fresh)
	if err != nil {
		return validation, err
	}
	if connection.AccountEpoch != fresh.AccountEpoch {
		return validation, errors.New("settlement belongs to a replaced connection epoch")
	}
	if connection.Status != store.ConnectionActive {
		return validation, errors.New("settlement cannot transmit while the connection is " + connection.Status)
	}
	validation.connection = connection
	validation.settler = settler
	return validation, nil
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

func (g *Gateway) expireSettlementIfDue(ctx context.Context, question store.ProviderQuestion) (store.ProviderQuestion, bool, error) {
	now := g.now().UnixMilli()
	if question.ExpiresAt == 0 || question.ExpiresAt > now {
		return question, false, nil
	}
	expired, err := g.store.ExpireQuestionSettlement(ctx, question.QuestionID, question.SettlementRemoteKey, now)
	return expired, true, err
}

func (g *Gateway) settlementRequestContext(ctx context.Context, question store.ProviderQuestion) (context.Context, context.CancelFunc) {
	if question.ExpiresAt == 0 {
		return ctx, func() {}
	}
	remaining := time.UnixMilli(question.ExpiresAt).Sub(g.now())
	if remaining <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, remaining)
}

// transmitSettlement performs one settlement transmission only after the exact
// row has been revalidated under the connection lock. Every duplicate conflict
// is resolved through evidence-bearing readback, and the drive depth is bounded.
func (g *Gateway) transmitSettlement(ctx context.Context, question store.ProviderQuestion, depth int) (store.ProviderQuestion, error) {
	if depth > settlementMaxDriveDepth {
		return g.uncertainSettlement(ctx, question, "settlement drive exceeded its bounded reconciliation depth")
	}
	validation, err := g.validateSettlementDrive(ctx, question)
	if err != nil {
		return g.noteSettlementError(ctx, validation.question, err.Error())
	}
	if validation.terminal {
		return validation.question, nil
	}
	question = validation.question
	credential, err := credentialFor(ctx, g.custody, validation.connection)
	if err != nil {
		return g.noteSettlementError(ctx, question, err.Error())
	}
	// Credential lookup can be slow enough to cross the provider deadline. The
	// expiry check at validation time is therefore not sufficient: expire the
	// journaled row here, before any settlement byte can be transmitted.
	if expired, due, expireErr := g.expireSettlementIfDue(ctx, question); expireErr != nil {
		return question, expireErr
	} else if due {
		return expired, nil
	}
	sendCtx, cancel := g.settlementRequestContext(ctx, question)
	outcome, actionErr := validation.settler.SettleQuestion(sendCtx, SettleQuestionRequest{Connection: validation.connection, Credential: credential, ProviderRequestID: question.ProviderRequestID, RequestVersion: question.ProviderRequestVersion, Operation: question.SettlementOperation, Choice: question.SettledChoice, ContinuationRef: question.ContinuationRef, IdempotencyKey: question.SettlementRemoteKey, Now: g.now(), ExpiresAt: question.ExpiresAt, Clock: g.now})
	cancel()
	if actionErr != nil {
		if actionErr.Kind == settlementExpiredKind {
			expired, expireErr := g.store.ExpireQuestionSettlement(ctx, question.QuestionID, question.SettlementRemoteKey, g.now().UnixMilli())
			if expireErr != nil {
				return question, expireErr
			}
			return expired, nil
		}
		if actionErr.PreDispatch {
			return g.noteSettlementError(ctx, question, actionErr.Message)
		}
		if actionErr.Kind == "uncertain" {
			return g.uncertainSettlement(ctx, question, actionErr.Message)
		}
		if isDuplicateSettlementRejection(actionErr) {
			return g.reconcileSettlement(ctx, question, depth+1)
		}
		return g.noteSettlementError(ctx, question, actionErr.Message)
	}
	return g.confirmSettlement(ctx, question, outcome, "confirmation")
}

// settlementProofRef is the opaque reference stored in SQLite. It commits to
// the exact settlement identity without containing or revealing the provider
// continuation token itself.
func settlementProofRef(question store.ProviderQuestion) string {
	sum := sha256.Sum256([]byte("settlement-proof\x00" + question.ConnectionID + "\x00" + question.AccountEpoch + "\x00" + question.QuestionID + "\x00" + question.ProviderRequestID + "\x00" + fmt.Sprint(question.ProviderRequestVersion) + "\x00" + question.SettlementRemoteKey))
	return "settlement-proof/" + hex.EncodeToString(sum[:])
}

func publicSettlementReceipt(question store.ProviderQuestion, choice, ref, evidenceKind string) (jsontext.Value, error) {
	body, err := json.Marshal(map[string]any{
		"settled":      true,
		"request_id":   question.ProviderRequestID,
		"version":      question.ProviderRequestVersion,
		"choice":       choice,
		"receipt_ref":  ref,
		"evidence":     evidenceKind,
		"token_access": "private_custody",
	})
	if err != nil {
		return nil, err
	}
	return jsontext.Value(body), nil
}

func (g *Gateway) confirmSettlement(ctx context.Context, question store.ProviderQuestion, outcome SettlementOutcome, evidenceKind string) (store.ProviderQuestion, error) {
	if outcome.Token == "" || outcome.Choice != question.SettledChoice || outcome.RequestID != question.ProviderRequestID || outcome.Version != question.ProviderRequestVersion {
		return g.uncertainSettlement(ctx, question, "provider settlement confirmation did not verify the exact request identity and choice")
	}
	ref := settlementProofRef(question)
	putCtx, putCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	putErr := g.custody.Put(putCtx, ref, auth.Credential{AccessToken: outcome.Token, TokenType: "settlement-proof"})
	putCancel()
	if putErr != nil {
		if uncertain, markErr := g.uncertainSettlement(ctx, question, "settlement proof custody persistence failed after the provider confirmed"); markErr == nil {
			return uncertain, errors.Join(errors.New("settlement proof custody persistence failed"), putErr)
		}
		return question, errors.Join(errors.New("settlement proof custody persistence failed"), putErr)
	}
	receipt, receiptErr := publicSettlementReceipt(question, outcome.Choice, ref, evidenceKind)
	if receiptErr != nil {
		return question, receiptErr
	}
	var confirmed store.ProviderQuestion
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		confirmed, err = g.store.ConfirmQuestionSettlement(persistCtx, question.QuestionID, question.SettlementRemoteKey, receipt, ref, g.now().UnixMilli())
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
	// Because SQLite did not commit the reference, the freshly written proof is
	// otherwise orphaned; remove it before reporting the journal failure. First
	// re-read the row: an idempotent confirmation race may already have committed
	// the same reference, in which case this proof is live retry evidence rather
	// than an orphan.
	preserveProof := false
	if fresh, inspectErr := g.store.InspectProviderQuestion(context.WithoutCancel(ctx), question.QuestionID); inspectErr == nil {
		preserveProof = fresh.SettlementRemoteKey == question.SettlementRemoteKey && fresh.SettlementReceiptRef == ref && (fresh.State == "allowed" || fresh.State == "declined")
	}
	if !preserveProof {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		cleanupErr := g.custody.Delete(cleanupCtx, ref)
		cleanupCancel()
		if cleanupErr != nil {
			err = errors.Join(err, errors.New("orphaned settlement proof cleanup failed"), cleanupErr)
		}
	}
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
// own truth. A verified matching settlement is journaled as confirmed; an
// explicit authoritative non-delivery for the exact request identity makes one
// bounded retransmission safe; malformed or mismatched evidence never produces progress.
func (g *Gateway) reconcileSettlement(ctx context.Context, question store.ProviderQuestion, depth int) (store.ProviderQuestion, error) {
	if depth > settlementMaxDriveDepth {
		return g.uncertainSettlement(ctx, question, "settlement reconciliation exceeded its bounded drive depth")
	}
	validation, err := g.validateSettlementDrive(ctx, question)
	if err != nil {
		return g.noteSettlementError(ctx, validation.question, err.Error())
	}
	if validation.terminal {
		return validation.question, nil
	}
	question = validation.question
	credential, err := credentialFor(ctx, g.custody, validation.connection)
	if err != nil {
		return g.noteSettlementError(ctx, question, err.Error())
	}
	readCtx, cancel := g.settlementRequestContext(ctx, question)
	status, actionErr := validation.settler.InspectSettlement(readCtx, validation.connection, question.ProviderRequestID, question.ProviderRequestVersion, credential, g.now())
	cancel()
	if actionErr != nil {
		if actionErr.Kind == "uncertain" {
			return g.uncertainSettlement(ctx, question, actionErr.Message)
		}
		return g.noteSettlementError(ctx, question, "settlement reconciliation could not read the provider: "+actionErr.Message)
	}
	if status.RequestID != question.ProviderRequestID || status.Version != question.ProviderRequestVersion {
		return g.uncertainSettlement(ctx, question, "provider settlement readback did not verify the exact request identity and version")
	}
	if !status.Settled {
		// Negative evidence that nevertheless carries a positive choice or a
		// receipt token is internally contradictory. It is uncertainty, never
		// authorization to replay the decision.
		if status.Choice != "" || status.Token != "" {
			return g.uncertainSettlement(ctx, question, "provider settlement readback was contradictory negative evidence")
		}
		return g.transmitSettlement(ctx, question, depth+1)
	}
	if status.Choice != question.SettledChoice {
		return g.uncertainSettlement(ctx, question, "provider settlement choice does not match the journaled exact choice")
	}
	if status.Token == "" {
		return g.uncertainSettlement(ctx, question, "provider settlement readback carried no continuation token")
	}
	return g.confirmSettlement(ctx, question, SettlementOutcome{Token: status.Token, Choice: status.Choice, RequestID: status.RequestID, Version: status.Version}, "readback")
}

// ReconcileQuestionSettlement is the operator and recovery entry point for
// questions whose remote settlement is unresolved. It never transmits before
// reading the provider's own settlement state. A terminal pre-upgrade local
// decision is inert during automatic recovery, but an explicit operator
// reconciliation reopens it as uncertain so its exact journaled choice can be
// verified with the provider precisely once.
func (g *Gateway) ReconcileQuestionSettlement(ctx context.Context, questionID string) (store.ProviderQuestion, error) {
	if g == nil || g.store == nil || g.custody == nil {
		return store.ProviderQuestion{}, errors.New("typed gateway is not configured")
	}
	question, err := g.store.InspectProviderQuestion(ctx, questionID)
	if err != nil {
		return question, err
	}
	legacy := (question.State == "allowed" || question.State == "declined") && question.SettlementRemoteKey == "" && question.SettlementReceiptRef == "" && len(question.SettlementReceipt) == 0
	proofRecoveryCandidate := question.State == "allowed" && question.SettlementRemoteKey != "" && question.SettlementReceiptRef != ""
	if question.State != "settling" && question.State != "uncertain" && !legacy && !proofRecoveryCandidate {
		return question, nil
	}
	unlock := g.store.LockConnection(question.ConnectionID)
	defer unlock()
	fresh, err := g.store.InspectProviderQuestion(ctx, questionID)
	if err != nil {
		return fresh, err
	}
	legacy = (fresh.State == "allowed" || fresh.State == "declined") && fresh.SettlementRemoteKey == "" && fresh.SettlementReceiptRef == "" && len(fresh.SettlementReceipt) == 0
	if legacy {
		operation := "decline"
		if fresh.State == "allowed" {
			operation = "allow"
		}
		remoteKey := SettlementRemoteKey(fresh.QuestionID, fresh.ProviderRequestVersion, fresh.SettledChoice)
		recovered, recoverErr := g.store.RecoverLegacyQuestionSettlement(ctx, fresh.QuestionID, operation, remoteKey, g.now().UnixMilli())
		if recoverErr != nil {
			return recovered, recoverErr
		}
		fresh = recovered
	}
	if fresh.State != "settling" && fresh.State != "uncertain" {
		return g.recoverTerminalSettlementProof(ctx, fresh)
	}
	return g.reconcileSettlement(ctx, fresh, 0)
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

const (
	settlementProofReady   = "ready"
	settlementProofMissing = "missing"
)

// settlementProofRecord validates both the derived SQLite reference and the
// custody record's settlement-proof role before returning secret material.
// Accepting any ready bearer credential here would let a substituted OAuth
// custody key act as a settlement proof, so every mismatch is fail-closed.
func (g *Gateway) settlementProofRecord(ctx context.Context, question store.ProviderQuestion) (auth.Record, string, error) {
	var empty auth.Record
	if question.State != "allowed" || question.SettlementReceiptRef == "" {
		return empty, "", errors.New("settlement question is not remotely confirmed")
	}
	expectedRef := settlementProofRef(question)
	if question.SettlementReceiptRef != expectedRef {
		return empty, "", errors.New("settlement proof reference does not match the exact journaled settlement identity")
	}
	state := g.custody.State(ctx, question.SettlementReceiptRef)
	if state == auth.StateUnavailable {
		return empty, settlementProofMissing, nil
	}
	if state != auth.StateReady {
		return empty, "", errors.New("settlement proof custody record is not in a ready state")
	}
	record, err := g.custody.Get(ctx, question.SettlementReceiptRef)
	if err != nil {
		return empty, "", errors.New("settlement proof custody record is unavailable")
	}
	if record.State != auth.StateReady || record.Credential.TokenType != "settlement-proof" || record.Credential.AccessToken == "" {
		return empty, "", errors.New("settlement proof custody record has the wrong credential role")
	}
	return record, settlementProofReady, nil
}

// SettlementProofReady reports whether the exact verified proof for an allowed
// question is currently usable. It exposes only availability, never material.
func (g *Gateway) SettlementProofReady(ctx context.Context, questionID string) (bool, error) {
	question, err := g.store.InspectProviderQuestion(ctx, questionID)
	if err != nil {
		return false, err
	}
	_, availability, err := g.settlementProofRecord(ctx, question)
	if err != nil {
		return false, err
	}
	return availability == settlementProofReady, nil
}

// settlementProofFor loads the exact verified settlement evidence for a
// question-gated action retry from private custody. SQLite carries only the
// opaque reference; the token itself never enters snapshots, views, receipts,
// or CLI output.
func (g *Gateway) settlementProofFor(ctx context.Context, question store.ProviderQuestion) (*SettlementProof, error) {
	record, availability, err := g.settlementProofRecord(ctx, question)
	if err != nil {
		return nil, err
	}
	if availability == settlementProofMissing {
		return nil, &ClassifiedError{Class: store.RoutineRecoverySettlementProof, Message: "settlement proof custody is missing after restore; reconcile the provider question before resuming the write"}
	}
	if availability != settlementProofReady {
		return nil, errors.New("settlement proof custody record is unavailable")
	}
	return &SettlementProof{RequestID: question.ProviderRequestID, Version: question.ProviderRequestVersion, Choice: question.SettledChoice, Token: record.Credential.AccessToken}, nil
}

// recoverConfirmedSettlementProof restores a missing terminal proof solely
// from evidence-bearing provider settlement readback. It performs no
// retransmission and writes no journal row: the remote evidence must prove the
// exact confirmed request/version/choice before custody.Put recreates the
// derived proof record atomically under the connection lock.
func (g *Gateway) recoverConfirmedSettlementProof(ctx context.Context, question store.ProviderQuestion) error {
	connection, settler, err := g.settlementDriveParts(ctx, question)
	if err != nil {
		return err
	}
	if connection.AccountEpoch != question.AccountEpoch {
		return errors.New("settlement proof recovery belongs to a replaced connection epoch")
	}
	if connection.Status != store.ConnectionActive {
		return errors.New("settlement proof recovery requires an active reauthenticated connection")
	}
	credential, err := credentialFor(ctx, g.custody, connection)
	if err != nil {
		return err
	}
	status, actionErr := settler.InspectSettlement(ctx, connection, question.ProviderRequestID, question.ProviderRequestVersion, credential, g.now())
	if actionErr != nil {
		return errors.New("settlement proof recovery could not read provider evidence: " + actionErr.Message)
	}
	if status.RequestID != question.ProviderRequestID || status.Version != question.ProviderRequestVersion {
		return errors.New("settlement proof recovery evidence did not verify the exact request identity")
	}
	if !status.Settled {
		if status.Choice != "" || status.Token != "" {
			return errors.New("settlement proof recovery readback was contradictory negative evidence")
		}
		return errors.New("settlement proof recovery found authoritative non-delivery for a locally confirmed settlement")
	}
	if status.Choice != question.SettledChoice || status.Token == "" {
		return errors.New("settlement proof recovery evidence did not verify the exact journaled choice")
	}
	putCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return g.custody.Put(putCtx, settlementProofRef(question), auth.Credential{AccessToken: status.Token, TokenType: "settlement-proof"})
}

// recoverTerminalSettlementProof handles one terminal confirmed question whose
// SQLite journal survived a portable restore while its private proof custody
// did not. Missing allowed proof is restored only through provider readback.
// Corrupt, substituted, or wrong-role records remain hard errors rather than
// being overwritten.
func (g *Gateway) recoverTerminalSettlementProof(ctx context.Context, question store.ProviderQuestion) (store.ProviderQuestion, error) {
	if question.State != "allowed" || question.SettlementRemoteKey == "" || question.SettlementReceiptRef == "" {
		return question, nil
	}
	_, availability, err := g.settlementProofRecord(ctx, question)
	if err != nil {
		return question, err
	}
	if availability == settlementProofReady {
		return question, nil
	}
	if availability != settlementProofMissing {
		return question, errors.New("settlement proof custody record is unavailable")
	}
	if err := g.recoverConfirmedSettlementProof(ctx, question); err != nil {
		return question, err
	}
	return question, nil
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
	if question.OriginatingTaskID != input.TaskID {
		return nil, errors.New("settlement question does not belong to the exact resumed task")
	}
	if question.OriginatingRunID != input.RunID {
		return nil, errors.New("settlement question does not belong to the exact resumed run")
	}
	if question.OriginatingStepID != input.StepID {
		return nil, errors.New("settlement question does not belong to the exact resumed step")
	}
	return g.settlementProofFor(ctx, question)
}
