package store

import "database/sql"

// oauthSchemaV13 records, for a hosted MCP connection, the authorization
// server discovered from the MCP endpoint (its issuer), the protected resource
// its tokens are bound to, and whether that server promises the
// authorization-response iss parameter. Operator-configured OAuth rows keep the
// empty defaults.
const oauthSchemaV13 = `ALTER TABLE oauth_configs ADD COLUMN issuer TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_configs ADD COLUMN resource TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_configs ADD COLUMN issuer_parameter_required INTEGER NOT NULL DEFAULT 0;
ALTER TABLE oauth_attempts ADD COLUMN issuer TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_attempts ADD COLUMN resource TEXT NOT NULL DEFAULT '';
ALTER TABLE oauth_attempts ADD COLUMN issuer_parameter_required INTEGER NOT NULL DEFAULT 0;
PRAGMA user_version=13;`

func migrateOAuthV12ToV13(tx *sql.Tx) error {
	_, err := tx.Exec(oauthSchemaV13)
	return err
}
