package store

// settlementSchema is the schema version 10 migration. It journals remote
// provider-question settlement durably: the exact provider-transmission
// idempotency key, the provider's confirmation receipt and continuation token,
// and the last delivery error, plus the exact settlement question a resumed
// routine step must carry back into its retried action.
const settlementSchema = `ALTER TABLE provider_questions ADD COLUMN settlement_operation TEXT NOT NULL DEFAULT '';
ALTER TABLE provider_questions ADD COLUMN settlement_remote_key TEXT NOT NULL DEFAULT '';
ALTER TABLE provider_questions ADD COLUMN settlement_receipt_json TEXT NOT NULL DEFAULT '';
ALTER TABLE provider_questions ADD COLUMN settlement_receipt_token TEXT NOT NULL DEFAULT '';
ALTER TABLE provider_questions ADD COLUMN settlement_error TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_steps ADD COLUMN settlement_question_id TEXT NOT NULL DEFAULT '';
PRAGMA user_version=10;`
