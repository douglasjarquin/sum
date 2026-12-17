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
	case "pending", "allowed", "declined", "invalidated", "expired":
		return true
	default:
		return false
	}
}

func scanQuestion(row interface{ Scan(...any) error }) (ProviderQuestion, error) {
	var q ProviderQuestion
	var target, choices, receipts string
	err := row.Scan(&q.QuestionID, &q.ConnectionID, &q.AccountEpoch, &q.Provider, &q.ProviderRequestID, &q.ProviderRequestVersion, &q.ProviderAction, &target, &choices, &q.OriginatingTaskID, &q.OriginatingRunID, &q.OriginatingStepID, &q.State, &q.SettledChoice, &q.SettledBy, &q.SettledAt, &q.SettlementIdempotencyKey, &q.ExpiresAt, &receipts, &q.ContinuationRef, &q.CreatedAt, &q.UpdatedAt)
	if err != nil {
		return q, err
	}
	q.Target = jsontext.Value(target)
	q.PriorCompletedStepReceipts = jsontext.Value(receipts)
	q.Choices = []string{}
	if err = json.Unmarshal([]byte(choices), &q.Choices); err != nil {
		return q, err
	}
	q.Choices = append([]string{}, q.Choices...)
	return q, nil
}

const questionColumns = `question_id,connection_id,account_epoch,provider,provider_request_id,provider_request_version,provider_action,target_json,choices_json,originating_task_id,originating_run_id,originating_step_id,state,settled_choice,settled_by,settled_at,settlement_idempotency_key,expires_at,prior_completed_step_receipts_json,continuation_ref,created_at,updated_at`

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
	_, err = tx.ExecContext(ctx, `INSERT INTO provider_questions(`+questionColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?,?,?,?,?)`, q.QuestionID, q.ConnectionID, q.AccountEpoch, q.Provider, q.ProviderRequestID, q.ProviderRequestVersion, q.ProviderAction, q.Target.String(), string(choices), q.OriginatingTaskID, q.OriginatingRunID, q.OriginatingStepID, q.State, q.SettledChoice, q.SettledBy, q.SettlementIdempotencyKey, q.ExpiresAt, q.PriorCompletedStepReceipts.String(), q.ContinuationRef, q.CreatedAt, q.UpdatedAt)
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

func (s *Store) SettleProviderQuestion(ctx context.Context, questionID, providerRequestID string, providerRequestVersion int64, operation, choice, settledBy, idempotencyKey string, now int64) (ProviderQuestion, error) {
	if questionID == "" || providerRequestID == "" || providerRequestVersion <= 0 || choice == "" || settledBy == "" || idempotencyKey == "" || now <= 0 {
		return ProviderQuestion{}, errors.New("question settlement requires exact question, provider request, choice, settler, idempotency key, and time")
	}
	state := ""
	switch operation {
	case "allow":
		state = "allowed"
	case "decline":
		state = "declined"
	default:
		return ProviderQuestion{}, errors.New("question settlement operation must be allow or decline")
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
	if q.ProviderRequestID != providerRequestID || q.ProviderRequestVersion != providerRequestVersion {
		return q, errors.New("provider question request identity mismatch")
	}
	if operation == "decline" && choice == "allow" {
		return q, errors.New("decline settlement cannot reuse the allow choice")
	}
	choiceValid := false
	for _, item := range q.Choices {
		if item == choice {
			choiceValid = true
			break
		}
	}
	if operation == "decline" && choice == "decline" && len(q.Choices) == 1 && q.Choices[0] == "allow" {
		choiceValid = true
	}
	if !choiceValid {
		return q, errors.New("settlement choice is not one of the provider's exact choices")
	}
	if q.State != "pending" {
		if q.SettlementIdempotencyKey == idempotencyKey && q.State == state && q.SettledChoice == choice && q.SettledBy == settledBy {
			return q, tx.Commit()
		}
		if q.State == "expired" || q.State == "invalidated" {
			return q, errors.New("provider question is " + q.State)
		}
		return q, ErrQuestionAlreadySettled
	}
	if q.ExpiresAt != 0 && q.ExpiresAt <= now {
		if _, err = tx.ExecContext(ctx, `UPDATE provider_questions SET state='expired',updated_at=? WHERE question_id=? AND state='pending'`, now, questionID); err != nil {
			return q, err
		}
		if err = appendGlobalUpdate(ctx, tx, "provider_question"); err != nil {
			return q, err
		}
		if err = tx.Commit(); err != nil {
			return q, err
		}
		return q, errors.New("provider question expired")
	}
	result, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state=?,settled_choice=?,settled_by=?,settled_at=?,settlement_idempotency_key=?,updated_at=? WHERE question_id=? AND provider_request_id=? AND provider_request_version=? AND state='pending'`, state, choice, settledBy, now, idempotencyKey, now, questionID, providerRequestID, providerRequestVersion)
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

func (s *Store) RevalidateProviderQuestions(ctx context.Context, now int64) error {
	if now <= 0 {
		return errors.New("current time is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	expiredRows, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state='expired',updated_at=? WHERE state='pending' AND expires_at!=0 AND expires_at<=?`, now, now)
	if err != nil {
		return err
	}
	invalidatedRows, err := tx.ExecContext(ctx, `UPDATE provider_questions SET state='invalidated',updated_at=? WHERE state='pending' AND EXISTS (SELECT 1 FROM connections WHERE connections.connection_id=provider_questions.connection_id AND (connections.account_epoch!=provider_questions.account_epoch OR connections.status IN ('expired','locked','unavailable','reauth_required','removed')))`, now)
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
