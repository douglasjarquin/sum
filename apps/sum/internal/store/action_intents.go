package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"uuid"
)

const ActionIntentSettlementProofHoldPrefix = "settlement_proof_hold:"

var (
	ErrActionDigestMismatch       = errors.New("action idempotency key was reused with a different request digest")
	ErrActionInProgress           = errors.New("action intent is already in progress")
	ErrActionUncertain            = errors.New("action write is uncertain and requires reconciliation")
	ErrActionTerminal             = errors.New("action idempotency key already reached a terminal state")
	ErrActionCompletionSuperseded = errors.New("action intent outcome was superseded before ordinary completion")
)

type ActionAuthorization struct {
	ConnectionID string
	ActionID     string
	TargetScope  TargetScope
	GrantID      string
	TaskID       int64
	AttemptID    int64
	Now          int64
}

type ActionIntentInput struct {
	ConnectionID   string
	ActionID       string
	TargetScope    TargetScope
	GrantID        string
	TaskID         int64
	AttemptID      int64
	RunID          int64
	StepID         int64
	IdempotencyKey string
	RequestDigest  string
	Now            int64
}

type ActionIntent struct {
	ActionCallID       string      `json:"action_call_id"`
	IdempotencyKey     string      `json:"idempotency_key"`
	ConnectionID       string      `json:"connection_id"`
	AccountEpoch       string      `json:"account_epoch"`
	ActionID           string      `json:"action_id"`
	GrantID            string      `json:"grant_id,omitempty"`
	TargetScope        TargetScope `json:"target_scope"`
	RequestDigest      string      `json:"request_digest"`
	TaskID             int64       `json:"task_id,omitempty"`
	AttemptID          int64       `json:"attempt_id,omitempty"`
	RunID              int64       `json:"run_id,omitempty"`
	StepID             int64       `json:"step_id,omitempty"`
	State              string      `json:"state"`
	ReceiptJSON        string      `json:"receipt_json,omitempty"`
	ErrorText          string      `json:"error_text,omitempty"`
	ProviderQuestionID string      `json:"provider_question_id,omitempty"`
	CreatedAt          int64       `json:"created_at"`
	UpdatedAt          int64       `json:"updated_at"`
	ConfirmedAt        int64       `json:"confirmed_at,omitempty"`
}

type actionAuthorizationResult struct {
	connection Connection
	grant      ConnectionGrant
}

func authorizeActionTx(ctx context.Context, tx *sql.Tx, input ActionAuthorization) (actionAuthorizationResult, error) {
	var result actionAuthorizationResult
	if input.ConnectionID == "" || input.ActionID == "" || input.Now <= 0 {
		return result, errors.New("action authorization requires connection, action, and current time")
	}
	connection, err := scanConnection(tx.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE connection_id=?`, input.ConnectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return result, errors.New("connection not found")
	}
	if err != nil {
		return result, err
	}
	if connection.Status != ConnectionActive {
		return result, errors.New("connection is not active")
	}
	if !slices.Contains(connection.SupportedActions, input.ActionID) {
		return result, errors.New("action is not in the connection catalog")
	}
	if err = ValidateTargetScope(connection.Provider, input.TargetScope); err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+grantColumns+` FROM connection_grants WHERE connection_id=? AND account_epoch=? AND action_id=? AND revoked_at=0 AND (expires_at=0 OR expires_at>?) ORDER BY CASE grant_kind WHEN 'task' THEN 0 ELSE 1 END,created_at`, connection.ConnectionID, connection.AccountEpoch, input.ActionID, input.Now)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		grant, scanErr := scanGrant(rows)
		if scanErr != nil {
			return result, scanErr
		}
		if input.GrantID != "" && grant.GrantID != input.GrantID {
			continue
		}
		if grant.GrantKind == "task" && (grant.TaskID != input.TaskID || grant.AttemptID != input.AttemptID) {
			continue
		}
		if !TargetScopeCovers(connection.Provider, grant.TargetScope, input.TargetScope) {
			continue
		}
		result.connection = connection
		result.grant = grant
		return result, nil
	}
	if err = rows.Err(); err != nil {
		return result, err
	}
	if input.GrantID != "" {
		return result, errors.New("connection grant is missing, revoked, expired, or outside the caller and target scope")
	}
	return result, errors.New("no current connection grant covers this action, caller, epoch, and target")
}

func (s *Store) AuthorizeConnectionAction(ctx context.Context, input ActionAuthorization) (Connection, ConnectionGrant, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Connection{}, ConnectionGrant{}, err
	}
	defer tx.Rollback()
	result, err := authorizeActionTx(ctx, tx, input)
	if err != nil {
		return Connection{}, ConnectionGrant{}, err
	}
	if err = tx.Commit(); err != nil {
		return Connection{}, ConnectionGrant{}, err
	}
	return result.connection, result.grant, nil
}

func scanActionIntent(row interface{ Scan(...any) error }) (ActionIntent, error) {
	var intent ActionIntent
	var scope string
	err := row.Scan(&intent.ActionCallID, &intent.IdempotencyKey, &intent.ConnectionID, &intent.AccountEpoch, &intent.ActionID, &intent.GrantID, &scope, &intent.RequestDigest, &intent.TaskID, &intent.AttemptID, &intent.RunID, &intent.StepID, &intent.State, &intent.ReceiptJSON, &intent.ErrorText, &intent.ProviderQuestionID, &intent.CreatedAt, &intent.UpdatedAt, &intent.ConfirmedAt)
	if err != nil {
		return intent, err
	}
	intent.TargetScope, err = scanScope(scope)
	return intent, err
}

const actionIntentColumns = `action_call_id,idempotency_key,connection_id,account_epoch,action_id,grant_id,target_scope_json,request_digest,task_id,attempt_id,run_id,step_id,state,receipt_json,error_text,provider_question_id,created_at,updated_at,confirmed_at`

func (s *Store) BeginActionIntent(ctx context.Context, input ActionIntentInput) (ActionIntent, bool, error) {
	var intent ActionIntent
	if len(input.IdempotencyKey) == 0 || len(input.IdempotencyKey) > 256 || len(input.RequestDigest) != 64 {
		return intent, false, errors.New("mutating actions require a bounded idempotency key and SHA-256 request digest")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return intent, false, err
	}
	defer tx.Rollback()
	authorized, err := authorizeActionTx(ctx, tx, ActionAuthorization{ConnectionID: input.ConnectionID, ActionID: input.ActionID, TargetScope: input.TargetScope, GrantID: input.GrantID, TaskID: input.TaskID, AttemptID: input.AttemptID, Now: input.Now})
	if err != nil {
		return intent, false, err
	}
	reuse := func(existing ActionIntent) (ActionIntent, bool, error) {
		if existing.RequestDigest != input.RequestDigest || existing.ActionID != input.ActionID {
			return existing, false, ErrActionDigestMismatch
		}
		switch existing.State {
		case "confirmed":
			return existing, false, nil
		case "uncertain":
			return existing, false, ErrActionUncertain
		case "pending":
			// A settlement-proof hold is a journaled pre-dispatch state: the write
			// was reopened after its exact question was allowed, but private proof
			// custody was missing before any byte reached the provider. It may be
			// re-entered by the same exact routine invocation. An ordinary pending
			// row remains in-progress because it can represent a dispatched write.
			if strings.HasPrefix(existing.ErrorText, ActionIntentSettlementProofHoldPrefix) && existing.ProviderQuestionID != "" && input.RunID > 0 {
				var questionState, receiptRef string
				questionErr := tx.QueryRowContext(ctx, `SELECT state,settlement_receipt_ref FROM provider_questions WHERE question_id=? AND connection_id=? AND account_epoch=? AND originating_run_id=? AND originating_step_id=?`, existing.ProviderQuestionID, existing.ConnectionID, existing.AccountEpoch, input.RunID, input.StepID).Scan(&questionState, &receiptRef)
				if questionErr == nil && questionState == "allowed" && receiptRef != "" {
					reopened, reopenErr := tx.ExecContext(ctx, `UPDATE action_intents SET error_text='',updated_at=? WHERE action_call_id=? AND connection_id=? AND account_epoch=? AND state='pending' AND provider_question_id=?`, input.Now, existing.ActionCallID, existing.ConnectionID, existing.AccountEpoch, existing.ProviderQuestionID)
					if reopenErr != nil {
						return existing, false, reopenErr
					}
					if affected, affectedErr := reopened.RowsAffected(); affectedErr != nil {
						return existing, false, affectedErr
					} else if affected == 1 {
						if commitErr := tx.Commit(); commitErr != nil {
							return existing, false, commitErr
						}
						existing.ErrorText = ""
						existing.UpdatedAt = input.Now
						return existing, true, nil
					}
				}
			}
			return existing, false, ErrActionInProgress
		case "failed":
			if existing.ProviderQuestionID != "" && input.RunID > 0 {
				var questionState, receiptRef string
				questionErr := tx.QueryRowContext(ctx, `SELECT state,settlement_receipt_ref FROM provider_questions WHERE question_id=? AND connection_id=? AND account_epoch=? AND originating_run_id=? AND originating_step_id=?`, existing.ProviderQuestionID, existing.ConnectionID, existing.AccountEpoch, input.RunID, input.StepID).Scan(&questionState, &receiptRef)
				if questionErr == nil && questionState == "allowed" && receiptRef != "" {
					reopened, reopenErr := tx.ExecContext(ctx, `UPDATE action_intents SET state='pending',receipt_json='',error_text='',updated_at=?,confirmed_at=0 WHERE action_call_id=? AND connection_id=? AND account_epoch=? AND state='failed' AND provider_question_id=?`, input.Now, existing.ActionCallID, existing.ConnectionID, existing.AccountEpoch, existing.ProviderQuestionID)
					if reopenErr != nil {
						return existing, false, reopenErr
					}
					affected, affectedErr := reopened.RowsAffected()
					if affectedErr != nil {
						return existing, false, affectedErr
					}
					if affected == 1 {
						if commitErr := tx.Commit(); commitErr != nil {
							return existing, false, commitErr
						}
						existing.State = "pending"
						existing.ReceiptJSON = ""
						existing.ErrorText = ""
						existing.UpdatedAt = input.Now
						existing.ConfirmedAt = 0
						return existing, true, nil
					}
				}
			}
			return existing, false, ErrActionTerminal
		default:
			return existing, false, ErrActionTerminal
		}
	}
	intent, err = scanActionIntent(tx.QueryRowContext(ctx, `SELECT `+actionIntentColumns+` FROM action_intents WHERE connection_id=? AND account_epoch=? AND idempotency_key=?`, input.ConnectionID, authorized.connection.AccountEpoch, input.IdempotencyKey))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return intent, false, err
	}
	if err == nil {
		return reuse(intent)
	}
	scope, err := scopeJSON(input.TargetScope)
	if err != nil {
		return intent, false, err
	}
	intent = ActionIntent{ActionCallID: "ac_" + uuid.NewV7().String(), IdempotencyKey: input.IdempotencyKey, ConnectionID: input.ConnectionID, AccountEpoch: authorized.connection.AccountEpoch, ActionID: input.ActionID, GrantID: authorized.grant.GrantID, TargetScope: input.TargetScope, RequestDigest: input.RequestDigest, TaskID: input.TaskID, AttemptID: input.AttemptID, RunID: input.RunID, StepID: input.StepID, State: "pending", CreatedAt: input.Now, UpdatedAt: input.Now}
	_, err = tx.ExecContext(ctx, `INSERT INTO action_intents(`+actionIntentColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,'',?,?,0)`, intent.ActionCallID, intent.IdempotencyKey, intent.ConnectionID, intent.AccountEpoch, intent.ActionID, intent.GrantID, scope, intent.RequestDigest, intent.TaskID, intent.AttemptID, intent.RunID, intent.StepID, intent.State, intent.ReceiptJSON, intent.ErrorText, intent.CreatedAt, intent.UpdatedAt)
	if err != nil {
		existing, scanErr := scanActionIntent(tx.QueryRowContext(ctx, `SELECT `+actionIntentColumns+` FROM action_intents WHERE connection_id=? AND account_epoch=? AND idempotency_key=?`, input.ConnectionID, authorized.connection.AccountEpoch, input.IdempotencyKey))
		if scanErr == nil {
			return reuse(existing)
		}
		return intent, false, err
	}
	if err = tx.Commit(); err != nil {
		return intent, false, err
	}
	return intent, true, nil
}

// MarkActionIntentSettlementProofHold annotates a still-pending intent whose
// exact write was never dispatched because settlement-proof custody was
// missing. The state remains pending (it is not evidence of write failure),
// while the prefix lets the same exact invocation re-enter the journal after
// evidence-bearing proof recovery instead of hitting ErrActionInProgress.
func (s *Store) MarkActionIntentSettlementProofHold(ctx context.Context, actionCallID, connectionID, accountEpoch, errorText string, now int64) (ActionIntent, error) {
	if actionCallID == "" || connectionID == "" || accountEpoch == "" || now <= 0 {
		return ActionIntent{}, errors.New("settlement-proof hold requires exact action identity and time")
	}
	if !strings.HasPrefix(errorText, ActionIntentSettlementProofHoldPrefix) {
		errorText = ActionIntentSettlementProofHoldPrefix + " " + errorText
	}
	result, err := s.db.ExecContext(ctx, `UPDATE action_intents SET error_text=?,updated_at=? WHERE action_call_id=? AND connection_id=? AND account_epoch=? AND state='pending'`, errorText, now, actionCallID, connectionID, accountEpoch)
	if err != nil {
		return ActionIntent{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return ActionIntent{}, err
	}
	if affected == 0 {
		intent, inspectErr := s.InspectActionIntent(ctx, actionCallID)
		if inspectErr != nil {
			return intent, inspectErr
		}
		if intent.State == "pending" && intent.ErrorText == errorText {
			return intent, nil
		}
		return intent, ErrActionCompletionSuperseded
	}
	return s.InspectActionIntent(ctx, actionCallID)
}

func (s *Store) CompleteActionIntent(ctx context.Context, actionCallID, connectionID, accountEpoch, state, receiptJSON, errorText string, now int64) (ActionIntent, error) {
	return s.completeActionIntent(ctx, actionCallID, connectionID, accountEpoch, state, receiptJSON, errorText, "", now)
}

func (s *Store) completeActionIntent(ctx context.Context, actionCallID, connectionID, accountEpoch, state, receiptJSON, errorText, providerQuestionID string, now int64) (ActionIntent, error) {
	if state != "confirmed" && state != "failed" && state != "uncertain" && state != "invalidated" {
		return ActionIntent{}, errors.New("action completion state must be confirmed, failed, uncertain, or invalidated")
	}
	if connectionID == "" || accountEpoch == "" {
		return ActionIntent{}, errors.New("action completion requires the exact connection identity")
	}
	confirmedAt := int64(0)
	if state == "confirmed" {
		confirmedAt = now
	}
	result, err := s.db.ExecContext(ctx, `UPDATE action_intents SET state=?,receipt_json=?,error_text=?,provider_question_id=?,updated_at=?,confirmed_at=? WHERE action_call_id=? AND connection_id=? AND account_epoch=? AND state='pending'`, state, receiptJSON, errorText, providerQuestionID, now, confirmedAt, actionCallID, connectionID, accountEpoch)
	if err != nil {
		return ActionIntent{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return ActionIntent{}, err
	}
	if affected == 0 {
		intent, inspectErr := s.InspectActionIntent(ctx, actionCallID)
		if inspectErr != nil {
			return intent, inspectErr
		}
		if intent.ConnectionID == connectionID && intent.AccountEpoch == accountEpoch && intent.State == state && state != "uncertain" && intent.ReceiptJSON == receiptJSON && intent.ErrorText == errorText {
			return intent, nil
		}
		return intent, ErrActionCompletionSuperseded
	}
	return s.InspectActionIntent(ctx, actionCallID)
}

func (s *Store) ReconcileActionIntent(ctx context.Context, actionCallID, connectionID, accountEpoch, state, receiptJSON, errorText string, now int64) (ActionIntent, error) {
	if state != "confirmed" && state != "failed" && state != "uncertain" {
		return ActionIntent{}, errors.New("action reconciliation state must be confirmed, failed, or uncertain")
	}
	if connectionID == "" || accountEpoch == "" {
		return ActionIntent{}, errors.New("action reconciliation requires the exact connection identity")
	}
	confirmedAt := int64(0)
	if state == "confirmed" {
		confirmedAt = now
	}
	result, err := s.db.ExecContext(ctx, `UPDATE action_intents SET state=?,receipt_json=?,error_text=?,provider_question_id=?,updated_at=?,confirmed_at=? WHERE action_call_id=? AND connection_id=? AND account_epoch=? AND state='uncertain'`, state, receiptJSON, errorText, "", now, confirmedAt, actionCallID, connectionID, accountEpoch)
	if err != nil {
		return ActionIntent{}, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return ActionIntent{}, err
	}
	if affected == 0 {
		intent, inspectErr := s.InspectActionIntent(ctx, actionCallID)
		if inspectErr != nil {
			return intent, inspectErr
		}
		if intent.ConnectionID == connectionID && intent.AccountEpoch == accountEpoch && intent.State == state && intent.ReceiptJSON == receiptJSON && intent.ErrorText == errorText {
			return intent, nil
		}
		return intent, errors.New("action intent is no longer uncertain")
	}
	return s.InspectActionIntent(ctx, actionCallID)
}

func (s *Store) RevalidateActionIntents(ctx context.Context, now int64) error {
	if now <= 0 {
		return errors.New("current time is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE action_intents SET state='uncertain',error_text='connection identity changed before the write outcome was persisted',updated_at=? WHERE state='pending' AND error_text NOT LIKE ? AND EXISTS (SELECT 1 FROM connections WHERE connections.connection_id=action_intents.connection_id AND (connections.account_epoch!=action_intents.account_epoch OR connections.status IN ('expired','locked','unavailable','reauth_required','removed')))`, now, ActionIntentSettlementProofHoldPrefix+"%"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE action_intents SET state='uncertain',error_text='host restarted before the write outcome was persisted',updated_at=? WHERE state='pending' AND error_text NOT LIKE ?`, now, ActionIntentSettlementProofHoldPrefix+"%"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) InspectActionIntent(ctx context.Context, actionCallID string) (ActionIntent, error) {
	intent, err := scanActionIntent(s.db.QueryRowContext(ctx, `SELECT `+actionIntentColumns+` FROM action_intents WHERE action_call_id=?`, actionCallID))
	if errors.Is(err, sql.ErrNoRows) {
		return intent, errors.New("action intent not found")
	}
	return intent, err
}

func (s *Store) FindActionIntent(ctx context.Context, connectionID, accountEpoch, idempotencyKey string) (ActionIntent, error) {
	intent, err := scanActionIntent(s.db.QueryRowContext(ctx, `SELECT `+actionIntentColumns+` FROM action_intents WHERE connection_id=? AND account_epoch=? AND idempotency_key=?`, connectionID, accountEpoch, idempotencyKey))
	if errors.Is(err, sql.ErrNoRows) {
		return intent, errors.New("action intent not found")
	}
	return intent, err
}
