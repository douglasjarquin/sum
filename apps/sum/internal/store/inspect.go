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

func tableHasColumns(ctx context.Context, db *sql.DB, table string, required []string) (bool, error) {
	exists, err := tableExists(ctx, db, table)
	if err != nil || !exists {
		return exists, err
	}
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return false, err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, columnType string
		var notNull int
		var defaultValue any
		var primaryKey int
		if err = rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return false, err
		}
		columns[name] = true
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()
	for _, column := range required {
		if !columns[column] {
			return false, nil
		}
	}
	return true, nil
}

func sumCoreSchemaPresent(ctx context.Context, db *sql.DB) (bool, error) {
	requirements := map[string][]string{
		"spaces":   {"id", "name"},
		"threads":  {"id", "space_id", "revision"},
		"messages": {"id", "space_id", "text"},
	}
	for table, columns := range requirements {
		present, err := tableHasColumns(ctx, db, table, columns)
		if err != nil || !present {
			return present, err
		}
	}
	return true, nil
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
	coreSchema, err := sumCoreSchemaPresent(ctx, db)
	if err != nil {
		return info, err
	}
	if !coreSchema {
		return info, errors.New("database schema is not a recognized sum runtime schema")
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
