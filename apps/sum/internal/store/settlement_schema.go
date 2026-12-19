package store

import "database/sql"

// settlementSchema is the schema version 10 migration. It journals remote
// provider-question settlement durably: the exact provider-transmission
// idempotency key, the provider's public confirmation receipt and opaque
// continuation-token custody reference,
// and the last delivery error, plus the exact settlement question a resumed
// routine step must carry back into its retried action.
const settlementSchema = `ALTER TABLE provider_questions ADD COLUMN settlement_operation TEXT NOT NULL DEFAULT '';
ALTER TABLE provider_questions ADD COLUMN settlement_remote_key TEXT NOT NULL DEFAULT '';
ALTER TABLE provider_questions ADD COLUMN settlement_receipt_json TEXT NOT NULL DEFAULT '';
ALTER TABLE provider_questions ADD COLUMN settlement_receipt_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE provider_questions ADD COLUMN settlement_error TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_steps ADD COLUMN settlement_question_id TEXT NOT NULL DEFAULT '';`

// migrateSettlementV9ToV10 adds the remote-settlement journal and reconstructs
// exact waiting-step links for routines that were already waiting when the
// upgrade happened. Pre-upgrade allowed/declined rows were local decisions,
// not remote confirmations; they are explicitly annotated and must be
// recovered through the operator-initiated reconciliation path rather than
// being treated as proof-bearing settlements.
func migrateSettlementV9ToV10(tx *sql.Tx) error {
	if _, err := tx.Exec(settlementSchema); err != nil {
		return err
	}
	// Mutating gateway calls have an action intent carrying the exact provider
	// question. Use it only when the question's recorded run and step exactly
	// match the waiting routine step.
	if _, err := tx.Exec(`UPDATE routine_steps SET settlement_question_id=(
		SELECT provider_questions.question_id FROM action_intents
		JOIN provider_questions ON provider_questions.question_id=action_intents.provider_question_id
		WHERE action_intents.action_call_id=routine_steps.action_call_id
		AND provider_questions.originating_run_id=routine_steps.run_id
		AND provider_questions.originating_step_id=routine_steps.step_index
	) WHERE state='waiting_question' AND settlement_question_id='' AND action_call_id!='' AND EXISTS (
		SELECT 1 FROM action_intents
		JOIN provider_questions ON provider_questions.question_id=action_intents.provider_question_id
		WHERE action_intents.action_call_id=routine_steps.action_call_id
		AND provider_questions.originating_run_id=routine_steps.run_id
		AND provider_questions.originating_step_id=routine_steps.step_index
	)`); err != nil {
		return err
	}
	// Read-only gateway calls do not have action intents. Their waiting run
	// already carries the exact pending question; accept it only when its
	// provenance exactly matches this run and step.
	if _, err := tx.Exec(`UPDATE routine_steps SET settlement_question_id=(
		SELECT provider_questions.question_id FROM routine_runs
		JOIN provider_questions ON provider_questions.question_id=routine_runs.pending_question_id
		WHERE routine_runs.run_id=routine_steps.run_id
		AND provider_questions.originating_run_id=routine_steps.run_id
		AND provider_questions.originating_step_id=routine_steps.step_index
	) WHERE state='waiting_question' AND settlement_question_id='' AND EXISTS (
		SELECT 1 FROM routine_runs
		JOIN provider_questions ON provider_questions.question_id=routine_runs.pending_question_id
		WHERE routine_runs.run_id=routine_steps.run_id
		AND provider_questions.originating_run_id=routine_steps.run_id
		AND provider_questions.originating_step_id=routine_steps.step_index
	)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE provider_questions SET settlement_error='pre-upgrade local decision requires explicit reconciliation' WHERE state IN ('allowed','declined') AND settlement_remote_key='' AND settlement_receipt_ref=''`); err != nil {
		return err
	}
	if _, err := tx.Exec(`PRAGMA user_version=10`); err != nil {
		return err
	}
	return nil
}
