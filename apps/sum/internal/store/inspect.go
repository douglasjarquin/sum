package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type ConnectionInfo struct {
	ConnectionID string `json:"connection_id"`
	Provider     string `json:"provider"`
	Status       string `json:"status"`
	AccountEpoch string `json:"account_epoch"`
	HealthState  string `json:"health_state"`
	HealthReason string `json:"health_reason,omitempty"`
}

type ActionIntentInfo struct {
	ActionCallID   string `json:"action_call_id"`
	IdempotencyKey string `json:"idempotency_key"`
	ConnectionID   string `json:"connection_id"`
	AccountEpoch   string `json:"account_epoch"`
	TaskID         int64  `json:"task_id,omitempty"`
	AttemptID      int64  `json:"attempt_id,omitempty"`
	RunID          int64  `json:"run_id,omitempty"`
	StepID         int64  `json:"step_id,omitempty"`
	State          string `json:"state"`
}

type QuestionInfo struct {
	QuestionID           string `json:"question_id"`
	ConnectionID         string `json:"connection_id"`
	AccountEpoch         string `json:"account_epoch"`
	ProviderRequestID    string `json:"provider_request_id"`
	OriginatingTaskID    int64  `json:"originating_task_id,omitempty"`
	OriginatingRunID     int64  `json:"originating_run_id,omitempty"`
	OriginatingStepID    int64  `json:"originating_step_id,omitempty"`
	State                string `json:"state"`
	ContinuationRef      string `json:"continuation_ref,omitempty"`
	SettlementKeyPresent bool   `json:"settlement_key_present,omitempty"`
}

type RecoveryRunInfo struct {
	RunID          int64  `json:"run_id"`
	RoutineID      string `json:"routine_id"`
	TaskID         int64  `json:"task_id"`
	RecoveryClass  string `json:"recovery_class,omitempty"`
	RecoveryReason string `json:"recovery_reason,omitempty"`
}

type ContinuityGapInfo struct {
	RoutineID        string `json:"routine_id"`
	ConnectionID     string `json:"connection_id"`
	AccountEpoch     string `json:"account_epoch"`
	Owner            string `json:"owner,omitempty"`
	Repo             string `json:"repo,omitempty"`
	Reason           string `json:"reason,omitempty"`
	RecoveryClass    string `json:"recovery_class,omitempty"`
	ContinuityGapAt  int64  `json:"continuity_gap_at,omitempty"`
	CursorGeneration int64  `json:"cursor_generation,omitempty"`
}

type WorkerHarnessInfo struct {
	Harness    string `json:"harness"`
	Executable string `json:"executable,omitempty"`
}

// Info is a read-only inspection of a durable database. It is intended for
// diagnostics and pre-restore validation and never runs migrations.
type Info struct {
	Path                   string              `json:"path"`
	Exists                 bool                `json:"exists"`
	UserVersion            int64               `json:"user_version"`
	SupportedVersion       int64               `json:"supported_version"`
	Integrity              string              `json:"integrity,omitempty"`
	SpaceCount             int64               `json:"space_count"`
	ActiveTaskCount        int64               `json:"active_task_count"`
	ActiveRoutineCount     int64               `json:"active_routine_count"`
	UncertainAttemptCount  int64               `json:"uncertain_attempt_count"`
	UncertainIntentCount   int64               `json:"uncertain_intent_count"`
	PendingQuestionCount   int64               `json:"pending_question_count"`
	RecoveryRunCount       int64               `json:"recovery_run_count"`
	ActiveWorkerIntentRows []int64             `json:"active_worker_intent_rows,omitempty"`
	UncertainActionIDs     []string            `json:"uncertain_action_ids,omitempty"`
	PendingQuestionIDs     []string            `json:"pending_question_ids,omitempty"`
	RecoveryRunIDs         []int64             `json:"recovery_run_ids,omitempty"`
	ContinuityGapCount     int64               `json:"continuity_gap_count"`
	Spaces                 []string            `json:"spaces,omitempty"`
	Connections            []ConnectionInfo    `json:"connections,omitempty"`
	UncertainActions       []ActionIntentInfo  `json:"uncertain_actions,omitempty"`
	PendingQuestions       []QuestionInfo      `json:"pending_questions,omitempty"`
	RecoveryRuns           []RecoveryRunInfo   `json:"recovery_runs,omitempty"`
	ContinuityGaps         []ContinuityGapInfo `json:"continuity_gaps,omitempty"`
	WorkerHarnesses        []WorkerHarnessInfo `json:"worker_harnesses,omitempty"`
}

func tableExists(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var found int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&found); err != nil {
		return false, err
	}
	return found != 0, nil
}

func countIf(ctx context.Context, db *sql.DB, exists bool, query string, args ...any) (int64, error) {
	if !exists {
		return 0, nil
	}
	var count int64
	if err := db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func copyInspectionFile(source, destination string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("database inspection source is not a regular file")
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, input)
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Chmod(destination, 0600)
}

func isolatedDatabaseCopy(path string) (string, func(), error) {
	tempDir, err := os.MkdirTemp("", "sum-store-inspect-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tempDir) }
	if err = os.Chmod(tempDir, 0700); err != nil {
		cleanup()
		return "", nil, err
	}
	copyPath := filepath.Join(tempDir, "state.sqlite")
	if err = copyInspectionFile(path, copyPath); err != nil {
		cleanup()
		return "", nil, err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		source := path + suffix
		info, statErr := os.Lstat(source)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			cleanup()
			return "", nil, statErr
		}
		if !info.Mode().IsRegular() {
			cleanup()
			return "", nil, fmt.Errorf("database inspection sidecar %s is not a regular file", suffix)
		}
		if err = copyInspectionFile(source, copyPath+suffix); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return copyPath, cleanup, nil
}

var sumInitialTables = []string{
	"spaces",
	"threads",
	"projects",
	"project_requests",
	"tool_receipts",
	"messages",
	"attempts",
	"assistant_chunks",
	"continuations",
	"continuation_requests",
	"cancellation_requests",
	"updates",
	"request_keys",
	"requests",
	"memory",
	"skill_sources",
	"skill_requests",
	"decisions",
	"decision_requests",
	"results",
	"result_requests",
	"views",
	"view_requests",
}

var sumWorkTables = []string{
	"work_tasks",
	"work_dependencies",
	"work_holds",
	"work_decisions",
	"work_intents",
	"work_reports",
	"work_writers",
	"work_requests",
}

var sumConnectionTables = []string{
	"connections",
	"connection_grants",
	"action_intents",
	"provider_questions",
	"oauth_attempts",
	"oauth_configs",
}

var sumRoutineTables = []string{
	"routines",
	"routine_revisions",
	"routine_requests",
	"routine_occurrences",
	"routine_trigger_sources",
	"routine_deliveries",
	"routine_runs",
	"routine_steps",
}

var sumEventTables = []string{
	"routine_event_cursors",
	"routine_event_screenings",
}

var sumDomainTables = []string{
	"memory_edit_requests",
	"skill_edit_requests",
	"attempt_served_sources",
}

var sumTaskMutationTables = []string{
	"work_mutation_requests",
}

func sumSchemaTablesForVersion(version int64) ([]string, bool) {
	if version < 1 || version > SchemaVersion {
		return nil, false
	}
	tables := append([]string{}, sumInitialTables...)
	if version >= 2 {
		tables = append(tables, sumWorkTables...)
	}
	if version == 3 {
		tables = append(tables, "work_selections")
	}
	if version >= 4 {
		tables = append(tables, "work_selections", "work_selection_latest")
	}
	if version >= 5 {
		tables = append(tables, sumConnectionTables...)
	}
	if version >= 7 {
		tables = append(tables, sumRoutineTables...)
	}
	if version >= 8 {
		tables = append(tables, sumEventTables...)
	}
	if version >= 9 {
		tables = append(tables, sumDomainTables...)
	}
	if version >= 11 {
		tables = append(tables, sumTaskMutationTables...)
	}
	return tables, true
}

type sumColumnExpectation struct {
	name         string
	declaredType string
	notNull      bool
	primaryKey   bool
}

var sumCoreTableColumns = map[string][]sumColumnExpectation{
	"spaces": {
		{name: "id", declaredType: "INTEGER", primaryKey: true},
		{name: "name", declaredType: "TEXT", notNull: true},
	},
	"threads": {
		{name: "id", declaredType: "INTEGER", primaryKey: true},
		{name: "space_id", declaredType: "INTEGER", notNull: true},
		{name: "revision", declaredType: "INTEGER", notNull: true},
	},
	"messages": {
		{name: "id", declaredType: "INTEGER", primaryKey: true},
		{name: "space_id", declaredType: "INTEGER", notNull: true},
		{name: "text", declaredType: "TEXT", notNull: true},
	},
}

type sumColumnInfo struct {
	declaredType string
	notNull      int
	primaryKey   int
}

func normalizeSQLiteType(value string) string {
	return strings.ToUpper(strings.Join(strings.Fields(value), " "))
}

func tableColumnInfo(ctx context.Context, db *sql.DB, table string) (map[string]sumColumnInfo, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return nil, err
	}
	columns := map[string]sumColumnInfo{}
	for rows.Next() {
		var cid int
		var name, columnType string
		var notNull int
		var defaultValue any
		var primaryKey int
		if err = rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return nil, err
		}
		columns[name] = sumColumnInfo{declaredType: columnType, notNull: notNull, primaryKey: primaryKey}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	return columns, rows.Close()
}

func uniqueConstraintOnColumn(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA index_list(`+table+`)`)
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
		if unique == 1 && partial == 0 {
			indexes = append(indexes, name)
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err = rows.Close(); err != nil {
		return false, err
	}
	for _, index := range indexes {
		columnRows, queryErr := db.QueryContext(ctx, `SELECT name FROM pragma_index_info(?) ORDER BY seqno`, index)
		if queryErr != nil {
			return false, queryErr
		}
		columns := []string{}
		for columnRows.Next() {
			var name string
			if err = columnRows.Scan(&name); err != nil {
				columnRows.Close()
				return false, err
			}
			columns = append(columns, name)
		}
		if err = columnRows.Err(); err != nil {
			columnRows.Close()
			return false, err
		}
		if err = columnRows.Close(); err != nil {
			return false, err
		}
		if len(columns) == 1 && columns[0] == column {
			return true, nil
		}
	}
	return false, nil
}

func foreignKeyOnColumn(ctx context.Context, db *sql.DB, table, column, referencedTable, referencedColumn string) (bool, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA foreign_key_list(`+table+`)`)
	if err != nil {
		return false, err
	}
	type foreignKeyRow struct {
		targetTable  string
		from         string
		targetColumn sql.NullString
	}
	groups := map[int][]foreignKeyRow{}
	for rows.Next() {
		var id, sequence int
		var row foreignKeyRow
		var onUpdate, onDelete, match string
		if err = rows.Scan(&id, &sequence, &row.targetTable, &row.from, &row.targetColumn, &onUpdate, &onDelete, &match); err != nil {
			rows.Close()
			return false, err
		}
		groups[id] = append(groups[id], row)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	if err = rows.Close(); err != nil {
		return false, err
	}
	for _, group := range groups {
		if len(group) != 1 {
			continue
		}
		row := group[0]
		if row.from == column && row.targetTable == referencedTable && row.targetColumn.Valid && row.targetColumn.String == referencedColumn {
			return true, nil
		}
	}
	return false, nil
}

// versionedSumColumnExpectations are additive schema invariants introduced by
// later migrations. Ownership must prove them when the database claims the
// corresponding user_version; a version label alone is never sufficient.
var versionedSumColumnExpectations = map[int64]map[string][]sumColumnExpectation{
	13: {
		"oauth_configs": {
			{name: "issuer", declaredType: "TEXT", notNull: true},
			{name: "resource", declaredType: "TEXT", notNull: true},
			{name: "issuer_parameter_required", declaredType: "INTEGER", notNull: true},
		},
		"oauth_attempts": {
			{name: "issuer", declaredType: "TEXT", notNull: true},
			{name: "resource", declaredType: "TEXT", notNull: true},
			{name: "issuer_parameter_required", declaredType: "INTEGER", notNull: true},
		},
	},
	12: {
		"work_intents": {
			{name: "delegation_id", declaredType: "TEXT", notNull: true},
		},
	},
	11: {
		"attempt_served_sources": {
			{name: "delivery_state", declaredType: "TEXT", notNull: true},
			{name: "delivered_at", declaredType: "INTEGER", notNull: true},
			{name: "handoff_ref", declaredType: "TEXT", notNull: true},
		},
		"work_mutation_requests": {
			{name: "space_id", declaredType: "INTEGER", notNull: true, primaryKey: true},
			{name: "request_id", declaredType: "TEXT", notNull: true, primaryKey: true},
			{name: "mutation", declaredType: "TEXT", notNull: true},
			{name: "task_id", declaredType: "INTEGER", notNull: true},
			{name: "fingerprint", declaredType: "TEXT", notNull: true},
			{name: "response_json", declaredType: "TEXT", notNull: true},
			{name: "created_at", declaredType: "INTEGER", notNull: true},
		},
	},
	10: {
		"provider_questions": {
			{name: "settlement_operation", declaredType: "TEXT", notNull: true},
			{name: "settlement_remote_key", declaredType: "TEXT", notNull: true},
			{name: "settlement_receipt_json", declaredType: "TEXT", notNull: true},
			{name: "settlement_receipt_ref", declaredType: "TEXT", notNull: true},
			{name: "settlement_error", declaredType: "TEXT", notNull: true},
		},
		"routine_steps": {
			{name: "settlement_question_id", declaredType: "TEXT", notNull: true},
		},
	},
}

func validateVersionedTableShape(ctx context.Context, db *sql.DB, version int64) error {
	claimVersions := make([]int64, 0, len(versionedSumColumnExpectations))
	for claimVersion := range versionedSumColumnExpectations {
		claimVersions = append(claimVersions, claimVersion)
	}
	sort.Slice(claimVersions, func(i, j int) bool { return claimVersions[i] < claimVersions[j] })
	for _, claimVersion := range claimVersions {
		if version < claimVersion {
			continue
		}
		tables := versionedSumColumnExpectations[claimVersion]
		tableNames := make([]string, 0, len(tables))
		for table := range tables {
			tableNames = append(tableNames, table)
		}
		sort.Strings(tableNames)
		for _, table := range tableNames {
			expectations := tables[table]
			columns, err := tableColumnInfo(ctx, db, table)
			if err != nil {
				return err
			}
			for _, expected := range expectations {
				actual, present := columns[expected.name]
				if !present {
					return fmt.Errorf("version %d table %s is missing migration column %s", claimVersion, table, expected.name)
				}
				if normalizeSQLiteType(actual.declaredType) != expected.declaredType {
					return fmt.Errorf("version %d table %s column %s has type %q instead of %s", claimVersion, table, expected.name, actual.declaredType, expected.declaredType)
				}
				if expected.notNull && actual.notNull == 0 {
					return fmt.Errorf("version %d table %s column %s is nullable", claimVersion, table, expected.name)
				}
				if expected.primaryKey && actual.primaryKey == 0 {
					return fmt.Errorf("version %d table %s column %s is missing primary-key placement", claimVersion, table, expected.name)
				}
				if !expected.primaryKey && actual.primaryKey != 0 {
					return fmt.Errorf("version %d table %s column %s has unexpected primary-key placement", claimVersion, table, expected.name)
				}
			}
		}
	}
	return nil
}

func validateCoreTableShape(ctx context.Context, db *sql.DB) error {
	for _, table := range []string{"spaces", "threads", "messages"} {
		columns, err := tableColumnInfo(ctx, db, table)
		if err != nil {
			return err
		}
		primaryKeyCount := 0
		for _, actual := range columns {
			if actual.primaryKey > 0 {
				primaryKeyCount++
			}
		}
		if primaryKeyCount != 1 {
			return fmt.Errorf("core table %s has %d primary-key columns instead of exactly one", table, primaryKeyCount)
		}
		for _, expected := range sumCoreTableColumns[table] {
			actual, present := columns[expected.name]
			if !present {
				return fmt.Errorf("core table %s is missing column %s", table, expected.name)
			}
			if normalizeSQLiteType(actual.declaredType) != expected.declaredType {
				return fmt.Errorf("core table %s column %s has type %q instead of %s", table, expected.name, actual.declaredType, expected.declaredType)
			}
			if expected.notNull && actual.notNull == 0 {
				return fmt.Errorf("core table %s column %s is nullable", table, expected.name)
			}
			if expected.primaryKey {
				if actual.primaryKey != 1 {
					return fmt.Errorf("core table %s column %s has incorrect primary-key placement", table, expected.name)
				}
			} else if actual.primaryKey != 0 {
				return fmt.Errorf("core table %s column %s has incorrect primary-key placement", table, expected.name)
			}
		}
	}
	constraints := []struct {
		table            string
		column           string
		unique           bool
		referencedTable  string
		referencedColumn string
	}{
		{table: "spaces", column: "name", unique: true},
		{table: "threads", column: "space_id", unique: true, referencedTable: "spaces", referencedColumn: "id"},
		{table: "messages", column: "space_id", referencedTable: "spaces", referencedColumn: "id"},
	}
	for _, constraint := range constraints {
		if constraint.unique {
			unique, err := uniqueConstraintOnColumn(ctx, db, constraint.table, constraint.column)
			if err != nil {
				return err
			}
			if !unique {
				return fmt.Errorf("core table %s column %s lacks its unique constraint", constraint.table, constraint.column)
			}
		}
		if constraint.referencedTable != "" {
			references, err := foreignKeyOnColumn(ctx, db, constraint.table, constraint.column, constraint.referencedTable, constraint.referencedColumn)
			if err != nil {
				return err
			}
			if !references {
				return fmt.Errorf("core table %s column %s lacks its foreign-key constraint", constraint.table, constraint.column)
			}
		}
	}
	return nil
}

func sumSchemaOwnershipError(reason string) error {
	return errors.New("database schema is not a recognized sum runtime schema: " + reason)
}

func validateSumSchemaOwnership(ctx context.Context, db *sql.DB, version int64) error {
	expectedList, supported := sumSchemaTablesForVersion(version)
	if !supported {
		return sumSchemaOwnershipError(fmt.Sprintf("schema version %d has no known sum table set", version))
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT GLOB 'sqlite_*' ORDER BY name`)
	if err != nil {
		return err
	}
	actual := map[string]bool{}
	actualList := []string{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		actual[name] = true
		actualList = append(actualList, name)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	expected := map[string]bool{}
	for _, table := range expectedList {
		expected[table] = true
	}
	missing := []string{}
	for _, table := range expectedList {
		if !actual[table] {
			missing = append(missing, table)
		}
	}
	unexpected := []string{}
	for _, table := range actualList {
		if !expected[table] {
			unexpected = append(unexpected, table)
		}
	}
	sort.Strings(missing)
	sort.Strings(unexpected)
	if len(missing) != 0 || len(unexpected) != 0 {
		reasons := []string{}
		if len(missing) != 0 {
			reasons = append(reasons, "missing sum tables "+strings.Join(missing, ","))
		}
		if len(unexpected) != 0 {
			reasons = append(reasons, "unexpected user tables "+strings.Join(unexpected, ","))
		}
		return sumSchemaOwnershipError(strings.Join(reasons, "; "))
	}
	objectRows, err := db.QueryContext(ctx, `SELECT type,name FROM sqlite_master WHERE type IN ('view','trigger') AND name NOT GLOB 'sqlite_*' ORDER BY type,name LIMIT 1`)
	if err != nil {
		return err
	}
	if objectRows.Next() {
		var objectType, name string
		if err = objectRows.Scan(&objectType, &name); err != nil {
			objectRows.Close()
			return err
		}
		objectRows.Close()
		return sumSchemaOwnershipError("unexpected schema " + objectType + " " + name)
	}
	if err = objectRows.Err(); err != nil {
		objectRows.Close()
		return err
	}
	if err = objectRows.Close(); err != nil {
		return err
	}
	if err = validateCoreTableShape(ctx, db); err != nil {
		return sumSchemaOwnershipError(err.Error())
	}
	if err = validateVersionedTableShape(ctx, db, version); err != nil {
		return sumSchemaOwnershipError(err.Error())
	}
	return nil
}

// Inspect opens a SQLite database read-only, collects schema and continuity
// facts, and performs no migrations or writes. A missing database is reported
// rather than created.
func Inspect(ctx context.Context, path string) (Info, error) {
	info := Info{Path: path, SupportedVersion: SchemaVersion}
	fileInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return info, nil
	}
	if err != nil {
		return info, err
	}
	if !fileInfo.Mode().IsRegular() {
		return info, errors.New("database path is not a regular file")
	}
	info.Exists = true
	copyPath, cleanup, err := isolatedDatabaseCopy(path)
	if err != nil {
		return info, fmt.Errorf("prepare isolated database inspection copy: %w", err)
	}
	defer cleanup()
	dsn := url.URL{Scheme: "file", Path: copyPath, RawQuery: "mode=ro&_pragma=query_only(1)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return info, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err = db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&info.UserVersion); err != nil {
		return info, err
	}
	if info.UserVersion > SchemaVersion {
		return info, fmt.Errorf("unsupported database version %d: this sum binary supports at most schema version %d; upgrade sum before opening or restoring this database", info.UserVersion, SchemaVersion)
	}
	if info.UserVersion == 0 {
		return info, nil
	}
	if err = validateSumSchemaOwnership(ctx, db, info.UserVersion); err != nil {
		return info, err
	}
	if err = db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&info.Integrity); err != nil {
		info.Integrity = "unavailable: " + err.Error()
	}
	if info.UserVersion < SchemaVersion {
		var spaces int64
		if err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM spaces`).Scan(&spaces); err == nil {
			info.SpaceCount = spaces
		}
		return info, nil
	}
	exists := map[string]bool{}
	for _, table := range []string{"spaces", "work_tasks", "work_intents", "routines", "routine_runs", "attempts", "action_intents", "provider_questions", "routine_event_cursors", "work_selections", "connections"} {
		exists[table], err = tableExists(ctx, db, table)
		if err != nil {
			return info, err
		}
	}
	if info.SpaceCount, err = countIf(ctx, db, exists["spaces"], `SELECT COUNT(*) FROM spaces`); err != nil {
		return info, err
	}
	if exists["spaces"] {
		rows, queryErr := db.QueryContext(ctx, `SELECT name FROM spaces ORDER BY name LIMIT 50`)
		if queryErr != nil {
			return info, queryErr
		}
		for rows.Next() {
			var name string
			if err = rows.Scan(&name); err != nil {
				rows.Close()
				return info, err
			}
			info.Spaces = append(info.Spaces, name)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return info, err
		}
		rows.Close()
	}
	if info.ActiveTaskCount, err = countIf(ctx, db, exists["work_tasks"], `SELECT COUNT(*) FROM work_tasks WHERE lifecycle IN ('open','active')`); err != nil {
		return info, err
	}
	if info.ActiveRoutineCount, err = countIf(ctx, db, exists["routines"], `SELECT COUNT(*) FROM routines WHERE state IN ('enabled','paused')`); err != nil {
		return info, err
	}
	if info.UncertainAttemptCount, err = countIf(ctx, db, exists["attempts"], `SELECT COUNT(*) FROM attempts WHERE state='uncertain'`); err != nil {
		return info, err
	}
	if info.UncertainIntentCount, err = countIf(ctx, db, exists["action_intents"], `SELECT COUNT(*) FROM action_intents WHERE state='uncertain'`); err != nil {
		return info, err
	}
	if info.PendingQuestionCount, err = countIf(ctx, db, exists["provider_questions"], `SELECT COUNT(*) FROM provider_questions WHERE state='pending'`); err != nil {
		return info, err
	}
	if info.RecoveryRunCount, err = countIf(ctx, db, exists["routine_runs"], `SELECT COUNT(*) FROM routine_runs WHERE state='waiting_recovery'`); err != nil {
		return info, err
	}
	if exists["routine_event_cursors"] {
		if info.ContinuityGapCount, err = countIf(ctx, db, true, `SELECT COUNT(*) FROM routine_event_cursors WHERE continuity_gap<>0 OR recovery_class<>''`); err != nil {
			return info, err
		}
		rows, queryErr := db.QueryContext(ctx, `SELECT routine_id,connection_id,account_epoch,owner,repo,continuity_gap_reason,recovery_class,continuity_gap_at,cursor_generation FROM routine_event_cursors WHERE continuity_gap<>0 OR recovery_class<>'' ORDER BY routine_id LIMIT 20`)
		if queryErr != nil {
			return info, queryErr
		}
		for rows.Next() {
			var item ContinuityGapInfo
			if err = rows.Scan(&item.RoutineID, &item.ConnectionID, &item.AccountEpoch, &item.Owner, &item.Repo, &item.Reason, &item.RecoveryClass, &item.ContinuityGapAt, &item.CursorGeneration); err != nil {
				rows.Close()
				return info, err
			}
			info.ContinuityGaps = append(info.ContinuityGaps, item)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return info, err
		}
		rows.Close()
	}
	if exists["work_intents"] {
		rows, queryErr := db.QueryContext(ctx, `SELECT id FROM work_intents WHERE state IN ('dispatching','ambiguous','started') ORDER BY id LIMIT 20`)
		if queryErr != nil {
			return info, queryErr
		}
		for rows.Next() {
			var id int64
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return info, err
			}
			info.ActiveWorkerIntentRows = append(info.ActiveWorkerIntentRows, id)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return info, err
		}
		rows.Close()
	}
	if exists["action_intents"] {
		rows, queryErr := db.QueryContext(ctx, `SELECT action_call_id,idempotency_key,connection_id,account_epoch,task_id,attempt_id,run_id,step_id,state FROM action_intents WHERE state='uncertain' ORDER BY created_at LIMIT 20`)
		if queryErr != nil {
			return info, queryErr
		}
		for rows.Next() {
			var item ActionIntentInfo
			if err = rows.Scan(&item.ActionCallID, &item.IdempotencyKey, &item.ConnectionID, &item.AccountEpoch, &item.TaskID, &item.AttemptID, &item.RunID, &item.StepID, &item.State); err != nil {
				rows.Close()
				return info, err
			}
			info.UncertainActions = append(info.UncertainActions, item)
			info.UncertainActionIDs = append(info.UncertainActionIDs, item.ActionCallID)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return info, err
		}
		rows.Close()
	}
	if exists["provider_questions"] {
		rows, queryErr := db.QueryContext(ctx, `SELECT question_id,connection_id,account_epoch,provider_request_id,originating_task_id,originating_run_id,originating_step_id,state,continuation_ref,settlement_idempotency_key<>'' FROM provider_questions WHERE state='pending' ORDER BY created_at LIMIT 20`)
		if queryErr != nil {
			return info, queryErr
		}
		for rows.Next() {
			var item QuestionInfo
			if err = rows.Scan(&item.QuestionID, &item.ConnectionID, &item.AccountEpoch, &item.ProviderRequestID, &item.OriginatingTaskID, &item.OriginatingRunID, &item.OriginatingStepID, &item.State, &item.ContinuationRef, &item.SettlementKeyPresent); err != nil {
				rows.Close()
				return info, err
			}
			info.PendingQuestions = append(info.PendingQuestions, item)
			info.PendingQuestionIDs = append(info.PendingQuestionIDs, item.QuestionID)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return info, err
		}
		rows.Close()
	}
	if exists["routine_runs"] {
		rows, queryErr := db.QueryContext(ctx, `SELECT run_id,routine_id,task_id,recovery_class,recovery_reason FROM routine_runs WHERE state='waiting_recovery' ORDER BY run_id LIMIT 20`)
		if queryErr != nil {
			return info, queryErr
		}
		for rows.Next() {
			var item RecoveryRunInfo
			if err = rows.Scan(&item.RunID, &item.RoutineID, &item.TaskID, &item.RecoveryClass, &item.RecoveryReason); err != nil {
				rows.Close()
				return info, err
			}
			info.RecoveryRuns = append(info.RecoveryRuns, item)
			info.RecoveryRunIDs = append(info.RecoveryRunIDs, item.RunID)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return info, err
		}
		rows.Close()
	}
	if exists["connections"] {
		rows, queryErr := db.QueryContext(ctx, `SELECT connection_id,provider,status,account_epoch,health_state,health_reason FROM connections ORDER BY created_at,connection_id LIMIT 50`)
		if queryErr != nil {
			return info, queryErr
		}
		for rows.Next() {
			var item ConnectionInfo
			if err = rows.Scan(&item.ConnectionID, &item.Provider, &item.Status, &item.AccountEpoch, &item.HealthState, &item.HealthReason); err != nil {
				rows.Close()
				return info, err
			}
			info.Connections = append(info.Connections, item)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return info, err
		}
		rows.Close()
	}
	if exists["work_selections"] {
		rows, queryErr := db.QueryContext(ctx, `SELECT DISTINCT harness,launch_json FROM work_selections WHERE harness<>'' ORDER BY harness LIMIT 50`)
		if queryErr != nil {
			return info, queryErr
		}
		seenHarness := map[string]bool{}
		for rows.Next() {
			var harness, launch string
			if err = rows.Scan(&harness, &launch); err != nil {
				rows.Close()
				return info, err
			}
			harness = strings.TrimSpace(harness)
			if harness == "" {
				continue
			}
			executable := ""
			var decoded struct {
				Executable string   `json:"executable"`
				Command    []string `json:"command_argv"`
			}
			if json.Unmarshal([]byte(launch), &decoded) == nil {
				executable = decoded.Executable
				if executable == "" && len(decoded.Command) != 0 {
					executable = decoded.Command[0]
				}
			}
			key := harness + "\x00" + executable
			if !seenHarness[key] {
				seenHarness[key] = true
				info.WorkerHarnesses = append(info.WorkerHarnesses, WorkerHarnessInfo{Harness: harness, Executable: executable})
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return info, err
		}
		rows.Close()
	}
	return info, nil
}
