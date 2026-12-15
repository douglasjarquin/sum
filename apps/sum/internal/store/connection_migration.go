package store

import (
	"database/sql"
	"fmt"
	"slices"
)

const providerQuestionsColumnList = `question_id,connection_id,account_epoch,provider,provider_request_id,provider_request_version,provider_action,target_json,choices_json,originating_task_id,originating_run_id,originating_step_id,state,settled_choice,settled_by,settled_at,settlement_idempotency_key,expires_at,prior_completed_step_receipts_json,continuation_ref,created_at,updated_at`

const providerQuestionsV6Schema = `CREATE TABLE provider_questions (
 question_id TEXT PRIMARY KEY,
 connection_id TEXT NOT NULL REFERENCES connections(connection_id),
 account_epoch TEXT NOT NULL,
 provider TEXT NOT NULL,
 provider_request_id TEXT NOT NULL,
 provider_request_version INTEGER NOT NULL,
 provider_action TEXT NOT NULL,
 target_json TEXT NOT NULL,
 choices_json TEXT NOT NULL,
 originating_task_id INTEGER NOT NULL DEFAULT 0,
 originating_run_id INTEGER NOT NULL DEFAULT 0,
 originating_step_id INTEGER NOT NULL DEFAULT 0,
 state TEXT NOT NULL,
 settled_choice TEXT NOT NULL DEFAULT '',
 settled_by TEXT NOT NULL DEFAULT '',
 settled_at INTEGER NOT NULL DEFAULT 0,
 settlement_idempotency_key TEXT NOT NULL DEFAULT '',
 expires_at INTEGER NOT NULL DEFAULT 0,
 prior_completed_step_receipts_json TEXT NOT NULL,
 continuation_ref TEXT NOT NULL DEFAULT '',
 created_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL,
 UNIQUE(connection_id,account_epoch,provider_request_id,provider_request_version)
);`

func tableColumns(tx *sql.Tx, table string) (map[string]bool, error) {
	columns := make(map[string]bool)
	rows, err := tx.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return columns, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return columns, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

func addColumnIfMissing(tx *sql.Tx, table, column, definition string) error {
	columns, err := tableColumns(tx, table)
	if err != nil {
		return err
	}
	if columns[column] {
		return nil
	}
	if _, err = tx.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s`, table, definition)); err != nil {
		return fmt.Errorf("add %s.%s: %w", table, column, err)
	}
	return nil
}

func indexColumns(tx *sql.Tx, index string) ([]string, error) {
	columns := []string{}
	rows, err := tx.Query(`SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
	if err != nil {
		return columns, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return columns, err
		}
		columns = append(columns, name)
	}
	return columns, rows.Err()
}

func providerQuestionsEpochScoped(tx *sql.Tx) (bool, error) {
	rows, err := tx.Query(`SELECT seq,name,"unique",origin,partial FROM pragma_index_list('provider_questions')`)
	if err != nil {
		return false, err
	}
	indexes := []string{}
	for rows.Next() {
		var sequence, unique, partial int
		var name, origin string
		if err = rows.Scan(&sequence, &name, &unique, &origin, &partial); err != nil {
			rows.Close()
			return false, err
		}
		if unique != 0 {
			indexes = append(indexes, name)
		}
	}
	if err = rows.Close(); err != nil {
		return false, err
	}
	if err = rows.Err(); err != nil {
		return false, err
	}
	want := []string{"connection_id", "account_epoch", "provider_request_id", "provider_request_version"}
	for _, index := range indexes {
		columns, columnErr := indexColumns(tx, index)
		if columnErr != nil {
			return false, columnErr
		}
		if slices.Equal(columns, want) {
			return true, nil
		}
	}
	return false, nil
}

func rebuildProviderQuestionsV6(tx *sql.Tx) error {
	if _, err := tx.Exec(`ALTER TABLE provider_questions RENAME TO provider_questions_v5_legacy`); err != nil {
		return fmt.Errorf("rename legacy provider questions: %w", err)
	}
	if _, err := tx.Exec(providerQuestionsV6Schema); err != nil {
		return fmt.Errorf("create epoch-scoped provider questions: %w", err)
	}
	copyRows := `INSERT INTO provider_questions (` + providerQuestionsColumnList + `) SELECT ` + providerQuestionsColumnList + ` FROM provider_questions_v5_legacy`
	if _, err := tx.Exec(copyRows); err != nil {
		return fmt.Errorf("copy provider questions: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE provider_questions_v5_legacy`); err != nil {
		return fmt.Errorf("drop legacy provider questions: %w", err)
	}
	return nil
}

func migrateConnectionsV5ToV6(tx *sql.Tx) error {
	additions := []struct {
		table      string
		column     string
		definition string
	}{
		{"action_intents", "grant_id", "grant_id TEXT NOT NULL DEFAULT ''"},
		{"oauth_attempts", "client_id", "client_id TEXT NOT NULL DEFAULT ''"},
		{"oauth_attempts", "auth_endpoint", "auth_endpoint TEXT NOT NULL DEFAULT ''"},
		{"oauth_attempts", "token_endpoint", "token_endpoint TEXT NOT NULL DEFAULT ''"},
		{"oauth_attempts", "identity_endpoint", "identity_endpoint TEXT NOT NULL DEFAULT ''"},
		{"oauth_attempts", "scopes_json", "scopes_json TEXT NOT NULL DEFAULT '[]'"},
		{"oauth_configs", "identity_endpoint", "identity_endpoint TEXT NOT NULL DEFAULT ''"},
	}
	for _, addition := range additions {
		if err := addColumnIfMissing(tx, addition.table, addition.column, addition.definition); err != nil {
			return err
		}
	}
	scoped, err := providerQuestionsEpochScoped(tx)
	if err != nil {
		return err
	}
	if scoped {
		return nil
	}
	return rebuildProviderQuestionsV6(tx)
}
