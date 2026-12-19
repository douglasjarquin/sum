package store

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"uuid"
)

var ErrQuestionAlreadySettled = errors.New("provider question is already settled")

type ProviderQuestion struct {
	QuestionID                 string         `json:"question_id"`
	ConnectionID               string         `json:"connection_id"`
	AccountEpoch               string         `json:"account_epoch"`
	Provider                   string         `json:"provider"`
	ProviderRequestID          string         `json:"provider_request_id"`
	ProviderRequestVersion     int64          `json:"provider_request_version"`
	ProviderAction             string         `json:"provider_action"`
	Target                     jsontext.Value `json:"target"`
	Choices                    []string       `json:"choices"`
	OriginatingTaskID          int64          `json:"originating_task_id,omitempty"`
	OriginatingRunID           int64          `json:"originating_run_id,omitempty"`
	OriginatingStepID          int64          `json:"originating_step_id,omitempty"`
	State                      string         `json:"state"`
	SettledChoice              string         `json:"settled_choice,omitempty"`
	SettledBy                  string         `json:"settled_by,omitempty"`
	SettledAt                  int64          `json:"settled_at,omitempty"`
	SettlementIdempotencyKey   string         `json:"settlement_idempotency_key,omitempty"`
	SettlementOperation        string         `json:"settlement_operation,omitempty"`
	SettlementRemoteKey        string         `json:"settlement_remote_key,omitempty"`
	SettlementReceipt          jsontext.Value `json:"settlement_receipt,omitempty"`
	SettlementReceiptRef       string         `json:"settlement_receipt_ref,omitempty"`
	SettlementError            string         `json:"settlement_error,omitempty"`
	ExpiresAt                  int64          `json:"expires_at,omitempty"`
	PriorCompletedStepReceipts jsontext.Value `json:"prior_completed_step_receipts"`
	ContinuationRef            string         `json:"continuation_ref,omitempty"`
	CreatedAt                  int64          `json:"created_at"`
	UpdatedAt                  int64          `json:"updated_at"`
}

type ProviderQuestionInput struct {
	ConnectionID               string
	ProviderRequestID          string
	ProviderRequestVersion     int64
	ProviderAction             string
	Target                     jsontext.Value
	Choices                    []string
	OriginatingTaskID          int64
	OriginatingRunID           int64
	OriginatingStepID          int64
	ExpiresAt                  int64
	PriorCompletedStepReceipts jsontext.Value
	ContinuationRef            string
}

func validQuestionState(state string) bool {
	switch state {
	case "pending", "settling", "uncertain", "allowed", "declined", "invalidated", "expired":
		return true
	default:
		return false
	}
}

func scanQuestion(row interface{ Scan(...any) error }) (ProviderQuestion, error) {
	var q ProviderQuestion
	var target, choices, receipts, settlementReceipt string
	err := row.Scan(&q.QuestionID, &q.ConnectionID, &q.AccountEpoch, &q.Provider, &q.ProviderRequestID, &q.ProviderRequestVersion, &q.ProviderAction, &target, &choices, &q.OriginatingTaskID, &q.OriginatingRunID, &q.OriginatingStepID, &q.State, &q.SettledChoice, &q.SettledBy, &q.SettledAt, &q.SettlementIdempotencyKey, &q.ExpiresAt, &receipts, &q.ContinuationRef, &q.CreatedAt, &q.UpdatedAt, &q.SettlementOperation, &q.SettlementRemoteKey, &settlementReceipt, &q.SettlementReceiptRef, &q.SettlementError)
	if err != nil {
		return q, err
	}
	q.Target = jsontext.Value(target)
	q.PriorCompletedStepReceipts = jsontext.Value(receipts)
	if settlementReceipt != "" {
		q.SettlementReceipt = jsontext.Value(settlementReceipt)
	}
	q.Choices = []string{}
	if err = json.Unmarshal([]byte(choices), &q.Choices); err != nil {
		return q, err
	}
	q.Choices = append([]string{}, q.Choices...)
	return q, nil
}

const questionColumns = `question_id,connection_id,account_epoch,provider,provider_request_id,provider_request_version,provider_action,target_json,choices_json,originating_task_id,originating_run_id,originating_step_id,state,settled_choice,settled_by,settled_at,settlement_idempotency_key,expires_at,prior_completed_step_receipts_json,continuation_ref,created_at,updated_at,settlement_operation,settlement_remote_key,settlement_receipt_json,settlement_receipt_ref,settlement_error`

func validateQuestionInput(input ProviderQuestionInput) error {
	if input.ConnectionID == "" || input.ProviderRequestID == "" || input.ProviderRequestVersion <= 0 || input.ProviderAction == "" {
		return errors.New("provider question requires connection, request id, positive version, and exact provider action")
	}
	if len(input.Target) == 0 || !input.Target.IsValid() {
		return errors.New("provider question target must be valid JSON")
	}
	if len(input.Choices) == 0 {
		return errors.New("provider question choices must be an explicit non-empty JSON slice")
	}
	for _, choice := range input.Choices {
		if choice == "" {
			return errors.New("provider question choices cannot contain an empty choice")
		}
	}
	if len(input.PriorCompletedStepReceipts) == 0 {
		input.PriorCompletedStepReceipts = jsontext.Value(`[]`)
	}
	if !input.PriorCompletedStepReceipts.IsValid() || !strings.HasPrefix(strings.TrimSpace(input.PriorCompletedStepReceipts.String()), "[") {
		return errors.New("prior step receipts must be a valid JSON array")
	}
	if input.ExpiresAt < 0 {
		return errors.New("provider question expiration cannot be negative")
	}
	return nil
}

func raiseProviderQuestionTx(ctx context.Context, tx *sql.Tx, input ProviderQuestionInput, now int64) (ProviderQuestion, bool, error) {
	if len(input.PriorCompletedStepReceipts) == 0 {
		input.PriorCompletedStepReceipts = jsontext.Value(`[]`)
	}
	if err := validateQuestionInput(input); err != nil {
		return ProviderQuestion{}, false, err
	}
	if now <= 0 {
		return ProviderQuestion{}, false, errors.New("current time is required")
	}
	if len(input.PriorCompletedStepReceipts) == 0 {
		input.PriorCompletedStepReceipts = jsontext.Value(`[]`)
	}
	choices, err := json.Marshal(append([]string{}, input.Choices...))
	if err != nil {
		return ProviderQuestion{}, false, err
	}
	connection, err := scanConnection(tx.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE connection_id=?`, input.ConnectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return ProviderQuestion{}, false, errors.New("connection not found")
	}
	if err != nil {
		return ProviderQuestion{}, false, err
	}
	if connection.Status != ConnectionActive && connection.Status != ConnectionPaused {
		return ProviderQuestion{}, false, errors.New("provider questions require an active or paused connection")
	}
	q := ProviderQuestion{QuestionID: "pq_" + uuid.NewV7().String(), ConnectionID: input.ConnectionID, AccountEpoch: connection.AccountEpoch, Provider: connection.Provider, ProviderRequestID: input.ProviderRequestID, ProviderRequestVersion: input.ProviderRequestVersion, ProviderAction: input.ProviderAction, Target: input.Target.Clone(), Choices: append([]string{}, input.Choices...), OriginatingTaskID: input.OriginatingTaskID, OriginatingRunID: input.OriginatingRunID, OriginatingStepID: input.OriginatingStepID, State: "pending", ExpiresAt: input.ExpiresAt, PriorCompletedStepReceipts: input.PriorCompletedStepReceipts.Clone(), ContinuationRef: input.ContinuationRef, CreatedAt: now, UpdatedAt: now}
	_, err = tx.ExecContext(ctx, `INSERT INTO provider_questions(`+questionColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?,?,?,?,?,'','','','','')`, q.QuestionID, q.ConnectionID, q.AccountEpoch, q.Provider, q.ProviderRequestID, q.ProviderRequestVersion, q.ProviderAction, q.Target.String(), string(choices), q.OriginatingTaskID, q.OriginatingRunID, q.OriginatingStepID, q.State, q.SettledChoice, q.SettledBy, q.SettlementIdempotencyKey, q.ExpiresAt, q.PriorCompletedStepReceipts.String(), q.ContinuationRef, q.CreatedAt, q.UpdatedAt)
	if err == nil {
		return q, true, nil
	}
	existing, scanErr := scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE connection_id=? AND account_epoch=? AND provider_request_id=? AND provider_request_version=?`, input.ConnectionID, q.AccountEpoch, input.ProviderRequestID, input.ProviderRequestVersion))
	if scanErr != nil {
		return q, false, err
	}
	if existing.ProviderAction != q.ProviderAction || existing.Target.String() != q.Target.String() || existing.AccountEpoch != q.AccountEpoch || !slices.Equal(existing.Choices, q.Choices) {
		return q, false, errors.New("provider question identity was reused with different content")
	}
	if existing.OriginatingTaskID != q.OriginatingTaskID || existing.OriginatingRunID != q.OriginatingRunID || existing.OriginatingStepID != q.OriginatingStepID {
		return q, false, errors.New("provider question identity was reused for a different originating operation")
	}
	return existing, false, nil
}

func (s *Store) RaiseProviderQuestion(ctx context.Context, input ProviderQuestionInput, now int64) (ProviderQuestion, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderQuestion{}, false, err
	}
	defer tx.Rollback()
	q, created, err := raiseProviderQuestionTx(ctx, tx, input, now)
	if err != nil {
		return q, false, err
	}
	if created {
		if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
			return q, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return q, false, err
	}
	return q, created, nil
}

func (s *Store) CompleteActionIntentWithProviderQuestion(ctx context.Context, actionCallID, connectionID, accountEpoch, errorText string, questionInput ProviderQuestionInput, now int64) (ActionIntent, ProviderQuestion, error) {
	if actionCallID == "" || connectionID == "" || accountEpoch == "" || errorText == "" || now <= 0 {
		return ActionIntent{}, ProviderQuestion{}, errors.New("provider-question action completion requires exact action identity, error, question, and time")
	}
	if questionInput.ConnectionID != connectionID {
		return ActionIntent{}, ProviderQuestion{}, errors.New("provider question connection does not match the action intent")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ActionIntent{}, ProviderQuestion{}, err
	}
	defer tx.Rollback()
	intentBefore, err := scanActionIntent(tx.QueryRowContext(ctx, `SELECT `+actionIntentColumns+` FROM action_intents WHERE action_call_id=? AND connection_id=? AND account_epoch=?`, actionCallID, connectionID, accountEpoch))
	if errors.Is(err, sql.ErrNoRows) {
		return ActionIntent{}, ProviderQuestion{}, ErrActionCompletionSuperseded
	}
	if err != nil {
		return ActionIntent{}, ProviderQuestion{}, err
	}
	if questionInput.OriginatingTaskID != intentBefore.TaskID || questionInput.OriginatingRunID != intentBefore.RunID || questionInput.OriginatingStepID != intentBefore.StepID {
		return ActionIntent{}, ProviderQuestion{}, errors.New("provider question origin does not match the action intent")
	}
	question, _, err := raiseProviderQuestionTx(ctx, tx, questionInput, now)
	if err != nil {
		return ActionIntent{}, ProviderQuestion{}, err
	}
	if question.AccountEpoch != accountEpoch || question.OriginatingTaskID != intentBefore.TaskID || question.OriginatingRunID != intentBefore.RunID || question.OriginatingStepID != intentBefore.StepID {
		return ActionIntent{}, ProviderQuestion{}, errors.New("provider question identity does not match the action intent")
	}
	result, err := tx.ExecContext(ctx, `UPDATE action_intents SET state='failed',receipt_json='',error_text=?,provider_question_id=?,updated_at=?,confirmed_at=0 WHERE action_call_id=? AND connection_id=? AND account_epoch=? AND state='pending'`, errorText, question.QuestionID, now, actionCallID, connectionID, accountEpoch)
	if err != nil {
		return ActionIntent{}, ProviderQuestion{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return ActionIntent{}, ProviderQuestion{}, err
	}
	if affected != 1 {
		return ActionIntent{}, ProviderQuestion{}, ErrActionCompletionSuperseded
	}
	intent, err := scanActionIntent(tx.QueryRowContext(ctx, `SELECT `+actionIntentColumns+` FROM action_intents WHERE action_call_id=?`, actionCallID))
	if err != nil {
		return ActionIntent{}, ProviderQuestion{}, err
	}
	if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
		return ActionIntent{}, ProviderQuestion{}, err
	}
	if err = tx.Commit(); err != nil {
		return ActionIntent{}, ProviderQuestion{}, err
	}
	return intent, question, nil
}

func (s *Store) InspectProviderQuestion(ctx context.Context, questionID string) (ProviderQuestion, error) {
	q, err := scanQuestion(s.db.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if errors.Is(err, sql.ErrNoRows) {
		return q, errors.New("provider question not found")
	}
	return q, err
}

func (s *Store) ProviderQuestionInSpace(ctx context.Context, space, questionID string) error {
	if !validSpace(space) || questionID == "" {
		return errors.New("provider question space and exact question id are required")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var spaceID int64
	if err = tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE name=?`, space).Scan(&spaceID); err != nil {
		return err
	}
	var found string
	err = tx.QueryRowContext(ctx, `SELECT provider_questions.question_id FROM provider_questions
		LEFT JOIN work_tasks origin_tasks ON origin_tasks.id=provider_questions.originating_task_id
		LEFT JOIN routine_runs origin_runs ON origin_runs.run_id=provider_questions.originating_run_id
		LEFT JOIN work_tasks routine_tasks ON routine_tasks.id=origin_runs.task_id
		WHERE provider_questions.question_id=? AND ((provider_questions.originating_task_id<>0 AND origin_tasks.space_id=? AND (provider_questions.originating_run_id=0 OR routine_tasks.space_id=?))
		OR (provider_questions.originating_task_id=0 AND provider_questions.originating_run_id<>0 AND routine_tasks.space_id=?))`, questionID, spaceID, spaceID, spaceID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("provider question is not in this space")
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListProviderQuestions(ctx context.Context, connectionID string) ([]ProviderQuestion, error) {
	questions := make([]ProviderQuestion, 0)
	query := `SELECT ` + questionColumns + ` FROM provider_questions`
	args := []any{}
	if connectionID != "" {
		query += ` WHERE connection_id=?`
		args = append(args, connectionID)
	}
	query += ` ORDER BY created_at,question_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return questions, err
	}
	defer rows.Close()
	for rows.Next() {
		q, scanErr := scanQuestion(rows)
		if scanErr != nil {
			return questions, scanErr
		}
		questions = append(questions, q)
	}
	return questions, rows.Err()
}

// SettlementDrive tells the settlement orchestrator how the operator's answer
// may progress after the exact-identity journal transition. Only the first
// winner of the pending-to-settling race may transmit without reconciliation;
// every later drive must reconcile with the provider first because a
// settlement request may already be in flight or applied.
type SettlementDrive string

const (
	SettlementTransmit  SettlementDrive = "transmit"
	SettlementReconcile SettlementDrive = "reconcile"
	SettlementNone      SettlementDrive = "none"
)

func settlementTargetState(operation string) string {
	if operation == "allow" {
		return "allowed"
	}
	return "declined"
}

func validateSettlementChoice(q ProviderQuestion, operation, choice string) error {
	// The reserved choices have fixed meanings and can never cross operations:
	// an allow submission cannot carry decline, and a decline submission cannot
	// carry allow. Non-reserved choices are provider-defined opaque options;
	// the operation remains the local disposition while the exact selected
	// option is transmitted and must later be confirmed verbatim.
	if operation == "allow" && choice == "decline" {
		return errors.New("allow settlement cannot carry the decline choice")
	}
	if operation == "decline" && choice == "allow" {
		return errors.New("decline settlement cannot reuse the allow choice")
	}
	choiceValid := false
	for _, item := range q.Choices {
		if item == choice {
			choiceValid = true
			break
		}
	}
	// A provider that offered only the reserved allow choice still needs a
	// negative path. In that one case decline is a synthetic local negative;
	// custom choice lists never acquire implicit options.
	if operation == "decline" && choice == "decline" && len(q.Choices) == 1 && q.Choices[0] == "allow" {
		choiceValid = true
	}
	if !choiceValid {
		return errors.New("settlement choice is not one of the provider's exact choices")
	}
	return nil
}

// BeginQuestionSettlement durably journals the operator's exact decision
// before any byte reaches the provider. The pending-to-settling transition is
// atomic, so two racing answers settle at most once: exactly one caller wins
// the transmit drive, while a matching re-answer of an in-flight settlement is
// a reconcile-first drive and a conflicting answer is rejected.
func (s *Store) BeginQuestionSettlement(ctx context.Context, questionID, providerRequestID string, providerRequestVersion int64, operation, choice, settledBy, idempotencyKey, remoteKey string, now int64) (ProviderQuestion, SettlementDrive, error) {
	if questionID == "" || providerRequestID == "" || providerRequestVersion <= 0 || choice == "" || settledBy == "" || idempotencyKey == "" || remoteKey == "" || now <= 0 {
		return ProviderQuestion{}, SettlementNone, errors.New("question settlement requires exact question, provider request, choice, settler, idempotency key, remote key, and time")
	}
	if operation != "allow" && operation != "decline" {
		return ProviderQuestion{}, SettlementNone, errors.New("question settlement operation must be allow or decline")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderQuestion{}, SettlementNone, err
	}
	defer tx.Rollback()
	q, err := scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if errors.Is(err, sql.ErrNoRows) {
		return q, SettlementNone, errors.New("provider question not found")
	}
	if err != nil {
		return q, SettlementNone, err
	}
	if q.ProviderRequestID != providerRequestID || q.ProviderRequestVersion != providerRequestVersion {
		return q, SettlementNone, errors.New("provider question request identity mismatch")
	}
	if err = validateSettlementChoice(q, operation, choice); err != nil {
		return q, SettlementNone, err
	}
	switch q.State {
	case "settling", "uncertain":
		if q.SettlementOperation == operation && q.SettledChoice == choice {
			return q, SettlementReconcile, tx.Commit()
		}
		return q, SettlementNone, errors.New("provider question settlement is already in flight with a different exact choice")
	case "allowed", "declined":
		if q.SettlementOperation == operation && q.SettledChoice == choice && q.SettlementIdempotencyKey == idempotencyKey && q.SettledBy == settledBy {
			return q, SettlementNone, tx.Commit()
		}
		return q, SettlementNone, ErrQuestionAlreadySettled
	case "expired", "invalidated":
		return q, SettlementNone, errors.New("provider question is " + q.State)
	}
	if q.State != "pending" {
		return q, SettlementNone, errors.New("provider question state does not accept settlement")
	}
	if q.ExpiresAt != 0 && q.ExpiresAt <= now {
		if _, err = tx.ExecContext(ctx, `UPDATE provider_questions SET state='expired',updated_at=? WHERE question_id=? AND state='pending'`, now, questionID); err != nil {
			return q, SettlementNone, err
		}
		if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
			return q, SettlementNone, err
		}
		if err = tx.Commit(); err != nil {
			return q, SettlementNone, err
		}
		return q, SettlementNone, errors.New("provider question expired")
	}
	result, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state='settling',settled_choice=?,settled_by=?,settled_at=?,settlement_idempotency_key=?,settlement_operation=?,settlement_remote_key=?,settlement_error='',updated_at=? WHERE question_id=? AND provider_request_id=? AND provider_request_version=? AND state='pending'`, choice, settledBy, now, idempotencyKey, operation, remoteKey, now, questionID, providerRequestID, providerRequestVersion)
	if err != nil {
		return q, SettlementNone, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return q, SettlementNone, err
	}
	if affected != 1 {
		return q, SettlementNone, ErrQuestionAlreadySettled
	}
	q, err = scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if err != nil {
		return q, SettlementNone, err
	}
	if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
		return q, SettlementNone, err
	}
	if err = tx.Commit(); err != nil {
		return q, SettlementNone, err
	}
	return q, SettlementTransmit, nil
}

// ConfirmQuestionSettlement journals the provider's verified settlement
// confirmation receipt and private continuation-token custody reference, then moves the question into
// its final remotely-settled state. The transition is exact-identity: it only
// applies to the in-flight settlement carrying the same remote key, and it is
// idempotent when the same confirmation is journaled again.
func (s *Store) ConfirmQuestionSettlement(ctx context.Context, questionID, remoteKey string, receiptJSON jsontext.Value, receiptRef string, now int64) (ProviderQuestion, error) {
	if questionID == "" || remoteKey == "" || len(receiptJSON) == 0 || !receiptJSON.IsValid() || receiptRef == "" || now <= 0 {
		return ProviderQuestion{}, errors.New("settlement confirmation requires exact question, remote key, valid receipt, continuation-token custody reference, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderQuestion{}, err
	}
	defer tx.Rollback()
	q, err := scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if errors.Is(err, sql.ErrNoRows) {
		return q, errors.New("provider question not found")
	}
	if err != nil {
		return q, err
	}
	if q.SettlementRemoteKey != remoteKey {
		return q, errors.New("settlement confirmation remote key does not match the in-flight settlement")
	}
	target := settlementTargetState(q.SettlementOperation)
	if q.State == target {
		if q.SettlementReceiptRef == receiptRef {
			return q, tx.Commit()
		}
		return q, errors.New("provider question is already remotely settled with a different receipt reference")
	}
	if q.State != "settling" && q.State != "uncertain" {
		return q, errors.New("provider question is " + q.State)
	}
	result, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state=?,settlement_receipt_json=?,settlement_receipt_ref=?,settlement_error='',updated_at=? WHERE question_id=? AND settlement_remote_key=? AND state IN ('settling','uncertain')`, target, receiptJSON.String(), receiptRef, now, questionID, remoteKey)
	if err != nil {
		return q, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return q, err
	}
	if affected != 1 {
		return q, ErrQuestionAlreadySettled
	}
	q, err = scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if err != nil {
		return q, err
	}
	if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
		return q, err
	}
	if err = tx.Commit(); err != nil {
		return q, err
	}
	return q, nil
}

// MarkQuestionSettlementUncertain records that the settlement response was
// lost or unverifiable after the request may have reached the provider. The
// question can only leave this state through reconciliation, never through a
// blind replay.
func (s *Store) MarkQuestionSettlementUncertain(ctx context.Context, questionID, remoteKey, errorText string, now int64) (ProviderQuestion, error) {
	if questionID == "" || remoteKey == "" || errorText == "" || now <= 0 {
		return ProviderQuestion{}, errors.New("uncertain settlement requires exact question, remote key, error, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderQuestion{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state='uncertain',settlement_error=?,updated_at=? WHERE question_id=? AND settlement_remote_key=? AND state='settling'`, errorText, now, questionID, remoteKey)
	if err != nil {
		return ProviderQuestion{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return ProviderQuestion{}, err
	}
	q, scanErr := scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if scanErr != nil {
		return q, scanErr
	}
	if affected != 1 {
		if q.State == "uncertain" && q.SettlementRemoteKey == remoteKey {
			return q, tx.Commit()
		}
		return q, errors.New("settlement could not become uncertain from its current state")
	}
	if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
		return q, err
	}
	if err = tx.Commit(); err != nil {
		return q, err
	}
	return q, nil
}

// NoteQuestionSettlementError journals a settlement error that did not dispatch
// any bytes to the provider, keeping the settlement drive alive without ever
// marking progress that did not happen.
func (s *Store) NoteQuestionSettlementError(ctx context.Context, questionID, remoteKey, errorText string, now int64) error {
	if questionID == "" || remoteKey == "" || errorText == "" || now <= 0 {
		return errors.New("settlement error note requires exact question, remote key, error, and time")
	}
	result, err := s.db.ExecContext(ctx, `UPDATE provider_questions SET settlement_error=?,updated_at=? WHERE question_id=? AND settlement_remote_key=? AND state='settling'`, errorText, now, questionID, remoteKey)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected > 1 {
		return errors.New("settlement error note matched multiple questions")
	}
	return nil
}

// RecoverLegacyQuestionSettlement explicitly reopens a pre-upgrade terminal
// local decision as an uncertain remote settlement. It preserves the exact
// operator choice and idempotency key, derives the missing operation from the
// terminal state, and is never part of automatic recovery: the caller must
// invoke reconciliation deliberately after upgrade.
func (s *Store) RecoverLegacyQuestionSettlement(ctx context.Context, questionID, operation, remoteKey string, now int64) (ProviderQuestion, error) {
	if questionID == "" || remoteKey == "" || now <= 0 || (operation != "allow" && operation != "decline") {
		return ProviderQuestion{}, errors.New("legacy settlement recovery requires exact question, operation, remote key, and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderQuestion{}, err
	}
	defer tx.Rollback()
	q, err := scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if errors.Is(err, sql.ErrNoRows) {
		return q, errors.New("provider question not found")
	}
	if err != nil {
		return q, err
	}
	if q.State != "allowed" && q.State != "declined" {
		return q, errors.New("provider question is not a terminal pre-upgrade local decision")
	}
	if settlementTargetState(operation) != q.State {
		return q, errors.New("legacy settlement operation does not match the terminal local decision")
	}
	if q.SettlementRemoteKey != "" || q.SettlementReceiptRef != "" || len(q.SettlementReceipt) != 0 {
		return q, errors.New("provider question already carries remote settlement evidence")
	}
	if q.SettledChoice == "" || q.SettlementIdempotencyKey == "" || q.SettledBy == "" {
		return q, errors.New("pre-upgrade local decision lacks the exact choice, settler, or idempotency key required for recovery")
	}
	if err = validateSettlementChoice(q, operation, q.SettledChoice); err != nil {
		return q, err
	}
	result, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state='uncertain',settlement_operation=?,settlement_remote_key=?,settlement_error='pre-upgrade local decision awaiting explicit provider reconciliation',updated_at=? WHERE question_id=? AND state=? AND settlement_remote_key='' AND settlement_receipt_ref=''`, operation, remoteKey, now, questionID, q.State)
	if err != nil {
		return q, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return q, err
	}
	if affected != 1 {
		return q, errors.New("legacy settlement recovery was superseded")
	}
	q, err = scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if err != nil {
		return q, err
	}
	if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
		return q, err
	}
	if err = tx.Commit(); err != nil {
		return q, err
	}
	return q, nil
}

// ExpireQuestionSettlement closes an unresolved settlement once its provider
// deadline has passed. The exact remote-key guard prevents a stale recovery
// drive from expiring a newer decision for the same question.
func (s *Store) ExpireQuestionSettlement(ctx context.Context, questionID, remoteKey string, now int64) (ProviderQuestion, error) {
	if questionID == "" || now <= 0 {
		return ProviderQuestion{}, errors.New("settlement expiration requires exact question and time")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ProviderQuestion{}, err
	}
	defer tx.Rollback()
	clause := `question_id=? AND state IN ('settling','uncertain') AND expires_at!=0 AND expires_at<=?`
	args := []any{now, questionID, now}
	if remoteKey != "" {
		clause += ` AND settlement_remote_key=?`
		args = append(args, remoteKey)
	}
	result, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state='expired',updated_at=? WHERE `+clause, args...)
	if err != nil {
		return ProviderQuestion{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return ProviderQuestion{}, err
	}
	q, scanErr := scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE question_id=?`, questionID))
	if scanErr != nil {
		return q, scanErr
	}
	if affected != 1 {
		if q.State == "expired" {
			return q, tx.Commit()
		}
		return q, errors.New("settlement could not expire from its current state")
	}
	if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
		return q, err
	}
	if err = tx.Commit(); err != nil {
		return q, err
	}
	return q, nil
}

// ListSettlementDrives returns the questions whose operator decision still
// owes the provider a confirmed remote settlement, so recovery can reconcile
// them after restart.
func (s *Store) ListSettlementDrives(ctx context.Context) ([]ProviderQuestion, error) {
	questions := make([]ProviderQuestion, 0)
	rows, err := s.db.QueryContext(ctx, `SELECT `+questionColumns+` FROM provider_questions WHERE state IN ('settling','uncertain') ORDER BY created_at,question_id`)
	if err != nil {
		return questions, err
	}
	defer rows.Close()
	for rows.Next() {
		q, scanErr := scanQuestion(rows)
		if scanErr != nil {
			return questions, scanErr
		}
		questions = append(questions, q)
	}
	return questions, rows.Err()
}

func (s *Store) RevalidateProviderQuestions(ctx context.Context, now int64) error {
	if now <= 0 {
		return errors.New("current time is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	expiredRows, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state='expired',updated_at=? WHERE state IN ('pending','settling','uncertain') AND expires_at!=0 AND expires_at<=?`, now, now)
	if err != nil {
		return err
	}
	invalidatedRows, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state='invalidated',updated_at=? WHERE state IN ('pending','settling','uncertain') AND EXISTS (SELECT 1 FROM connections WHERE connections.connection_id=provider_questions.connection_id AND (connections.account_epoch!=provider_questions.account_epoch OR connections.status IN ('expired','locked','unavailable','reauth_required','removed')))`, now)
	if err != nil {
		return err
	}
	expiredCount, err := expiredRows.RowsAffected()
	if err != nil {
		return err
	}
	invalidatedCount, err := invalidatedRows.RowsAffected()
	if err != nil {
		return err
	}
	if expiredCount+invalidatedCount > 0 {
		if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListSettlementProofRefs returns the exact settlement identity tuples behind
// journaled opaque custody references. An empty epoch selects every epoch so
// connection removal can also collect proofs left behind by earlier replacement
// cleanup. Callers must recompute DerivedRef before using SettlementReceiptRef.
func (s *Store) ListSettlementProofRefs(ctx context.Context, connectionID, accountEpoch string) ([]SettlementProofRefRow, error) {
	if connectionID == "" {
		return nil, errors.New("settlement proof cleanup requires a connection")
	}
	return s.listSettlementProofRefs(ctx, connectionID, accountEpoch, false)
}

// ListSettlementProofValidationRefs returns every exact settlement identity
// tuple that must be validated before provider evidence can be trusted. Unlike
// custody cleanup, this includes terminally confirmed remote settlements whose
// receipt reference is missing: that corrupt journal state is a fail-closed
// validation error, not proof that no private proof exists.
func (s *Store) ListSettlementProofValidationRefs(ctx context.Context, connectionID, accountEpoch string) ([]SettlementProofRefRow, error) {
	if connectionID == "" {
		return nil, errors.New("settlement proof validation requires a connection")
	}
	return s.listSettlementProofRefs(ctx, connectionID, accountEpoch, true)
}

func (s *Store) listSettlementProofRefs(ctx context.Context, connectionID, accountEpoch string, includeEmptyConfirmed bool) ([]SettlementProofRefRow, error) {
	query := `SELECT connection_id,account_epoch,question_id,provider_request_id,provider_request_version,settlement_remote_key,settlement_receipt_ref FROM provider_questions WHERE connection_id=? AND settlement_receipt_ref!=''`
	if includeEmptyConfirmed {
		query = `SELECT connection_id,account_epoch,question_id,provider_request_id,provider_request_version,settlement_remote_key,settlement_receipt_ref FROM provider_questions WHERE connection_id=? AND (settlement_receipt_ref!='' OR (state IN ('allowed','declined') AND settlement_remote_key!=''))`
	}
	args := []any{connectionID}
	if accountEpoch != "" {
		query += ` AND account_epoch=?`
		args = append(args, accountEpoch)
	}
	query += ` ORDER BY question_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := make([]SettlementProofRefRow, 0)
	for rows.Next() {
		var row SettlementProofRefRow
		if err := rows.Scan(&row.ConnectionID, &row.AccountEpoch, &row.QuestionID, &row.ProviderRequestID, &row.ProviderRequestVersion, &row.SettlementRemoteKey, &row.SettlementReceiptRef); err != nil {
			return nil, err
		}
		refs = append(refs, row)
	}
	return refs, rows.Err()
}
