package store

import "database/sql"

// delegationSchemaV12 binds every worker intent to the logical Thread
// delegation that launched it. Rows predating the migration carry an empty
// binding; delegation recovery treats them as unrelated rather than adopting
// them, because their provenance cannot be proven.
const delegationSchemaV12 = `ALTER TABLE work_intents ADD COLUMN delegation_id TEXT NOT NULL DEFAULT '';
PRAGMA user_version=12;`

func migrateDelegationV11ToV12(tx *sql.Tx) error {
	if _, err := tx.Exec(delegationSchemaV12); err != nil {
		return err
	}
	return nil
}
