package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"
)

type ResultCheck struct {
	Name    string `json:"name"`
	Command string `json:"command,omitempty"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
}

type SourceRef struct {
	Path   string `json:"path,omitempty"`
	Line   int64  `json:"line,omitempty"`
	Commit string `json:"commit,omitempty"`
	URL    string `json:"url,omitempty"`
}

type Result struct {
	ID            int64         `json:"id"`
	Kind          string        `json:"kind"`
	Content       string        `json:"content"`
	Origin        string        `json:"origin"`
	ArtifactHost  string        `json:"artifact_host,omitempty"`
	ArtifactPath  string        `json:"artifact_path,omitempty"`
	Revision      int64         `json:"revision"`
	EvidenceClass string        `json:"evidence_class"`
	TaskID        int64         `json:"task_id,omitempty"`
	AttemptID     int64         `json:"attempt_id,omitempty"`
	WorkIntentID  int64         `json:"work_intent_id,omitempty"`
	Checks        []ResultCheck `json:"checks"`
	SourceRefs    []SourceRef   `json:"source_refs"`
	ProducedBy    string        `json:"produced_by,omitempty"`
	ProducedAt    int64         `json:"produced_at,omitempty"`
	CandidateSHA  string        `json:"candidate_sha,omitempty"`
}

type ResultInput struct {
	Kind          string        `json:"kind"`
	Content       string        `json:"content"`
	Origin        string        `json:"origin"`
	ArtifactHost  string        `json:"artifact_host,omitempty"`
	ArtifactPath  string        `json:"artifact_path,omitempty"`
	EvidenceClass string        `json:"evidence_class,omitempty"`
	TaskID        int64         `json:"task_id,omitempty"`
	AttemptID     int64         `json:"attempt_id,omitempty"`
	WorkIntentID  int64         `json:"work_intent_id,omitempty"`
	Checks        []ResultCheck `json:"checks"`
	SourceRefs    []SourceRef   `json:"source_refs"`
	ProducedBy    string        `json:"produced_by,omitempty"`
	ProducedAt    int64         `json:"produced_at,omitempty"`
	CandidateSHA  string        `json:"candidate_sha,omitempty"`
}

func validKind(kind string) bool {
	switch kind {
	case "text", "markdown", "diff", "checks", "source_ref", "file":
		return true
	default:
		return false
	}
}

func validEvidenceClass(class string) bool {
	switch class {
	case "worker_report", "operator_report", "checked_evidence", "published_change":
		return true
	default:
		return false
	}
}

func validateResultInput(space, requestID string, input ResultInput) error {
	if !validSpace(space) || requestID == "" || input.Origin == "" || len(input.Origin) > 1024 || len(input.ArtifactHost) > 256 || len(input.ArtifactPath) > 4096 || !validKind(input.Kind) || len(input.Content) > 1024*1024 || ((input.ArtifactHost == "") != (input.ArtifactPath == "")) {
		return errors.New("invalid result")
	}
	if input.EvidenceClass != "" && !validEvidenceClass(input.EvidenceClass) {
		return errors.New("invalid result evidence class")
	}
	if input.TaskID < 0 || input.AttemptID < 0 || input.WorkIntentID < 0 || input.ProducedAt < 0 || len(input.ProducedBy) > 1024 || len(input.CandidateSHA) > 128 {
		return errors.New("invalid result provenance")
	}
	if len(input.Checks) > 64 || len(input.SourceRefs) > 128 {
		return errors.New("result checks and source references are bounded")
	}
	for _, check := range input.Checks {
		if check.Name == "" || len(check.Name) > 256 || len(check.Command) > 1024 || check.Status == "" || len(check.Status) > 64 || len(check.Summary) > 4096 {
			return errors.New("invalid result check")
		}
	}
	for _, ref := range input.SourceRefs {
		if len(ref.Path) > 4096 || len(ref.Commit) > 128 || len(ref.URL) > 4096 || ref.Line < 0 || (ref.Path == "" && ref.Commit == "" && ref.URL == "") {
			return errors.New("invalid result source reference")
		}
	}
	return nil
}

func normalizeResultInput(input ResultInput) ResultInput {
	if input.EvidenceClass == "" {
		input.EvidenceClass = "worker_report"
	}
	if input.ProducedBy == "" {
		input.ProducedBy = input.Origin
	}
	if input.ProducedAt == 0 {
		input.ProducedAt = time.Now().UnixMilli()
	}
	if input.Checks == nil {
		input.Checks = []ResultCheck{}
	}
	if input.SourceRefs == nil {
		input.SourceRefs = []SourceRef{}
	}
	return input
}

// RebaseRestoredArtifactPaths rewrites exact host-local runtime artifact
// locators after a validated restore moves their payload into a new runtime
// root. It is intentionally limited to exact absolute-path matches so remote
// artifacts, project artifacts, and provenance metadata are not rewritten.
func (s *Store) RebaseRestoredArtifactPaths(ctx context.Context, rebases map[string]string, localHosts []string) (int64, error) {
	var updated int64
	if len(rebases) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if len(localHosts) == 0 {
		return 0, errors.New("restored artifact path rebase requires the source host identity")
	}
	for oldPath, newPath := range rebases {
		if !filepath.IsAbs(oldPath) || !filepath.IsAbs(newPath) || len(oldPath) > 4096 || len(newPath) > 4096 || strings.ContainsAny(oldPath+newPath, "\x00") {
			return 0, errors.New("restored artifact path rebase requires bounded absolute paths")
		}
		for _, table := range []string{"results", "work_reports"} {
			args := []any{newPath, oldPath}
			placeholders := make([]string, 0, len(localHosts))
			for _, host := range localHosts {
				if host == "" || len(host) > 256 || strings.ContainsAny(host, "\x00") {
					return 0, errors.New("restored artifact host identity is invalid")
				}
				placeholders = append(placeholders, "?")
				args = append(args, host)
			}
			hostFilter := " AND artifact_host IN (" + strings.Join(placeholders, ",") + ")"
			result, execErr := tx.ExecContext(ctx, `UPDATE `+table+` SET artifact_path=?, artifact_host='local' WHERE artifact_path=?`+hostFilter, args...)
			if execErr != nil {
				return 0, execErr
			}
			rows, rowsErr := result.RowsAffected()
			if rowsErr != nil {
				return 0, rowsErr
			}
			updated += rows
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}

const resultColumns = `results.id,results.kind,results.content,results.origin,results.artifact_host,results.artifact_path,results.revision,results.evidence_class,results.task_id,results.attempt_id,results.work_intent_id,results.checks_json,results.source_refs_json,results.produced_by,results.produced_at,results.candidate_sha`

func scanResult(row interface{ Scan(...any) error }) (Result, error) {
	var result Result
	var checksJSON, refsJSON string
	err := row.Scan(&result.ID, &result.Kind, &result.Content, &result.Origin, &result.ArtifactHost, &result.ArtifactPath, &result.Revision, &result.EvidenceClass, &result.TaskID, &result.AttemptID, &result.WorkIntentID, &checksJSON, &refsJSON, &result.ProducedBy, &result.ProducedAt, &result.CandidateSHA)
	if err != nil {
		return result, err
	}
	result.Checks = []ResultCheck{}
	result.SourceRefs = []SourceRef{}
	if err = json.Unmarshal([]byte(checksJSON), &result.Checks); err != nil {
		return result, err
	}
	if err = json.Unmarshal([]byte(refsJSON), &result.SourceRefs); err != nil {
		return result, err
	}
	result.Checks = append([]ResultCheck{}, result.Checks...)
	result.SourceRefs = append([]SourceRef{}, result.SourceRefs...)
	return result, nil
}

func scanResultRows(rows *sql.Rows) ([]Result, error) {
	results := []Result{}
	for rows.Next() {
		result, err := scanResult(rows)
		if err != nil {
			return results, err
		}
		results = append(results, result)
	}
	return results, rows.Err()
}

func validateResultLinks(ctx context.Context, tx *sql.Tx, spaceID int64, input ResultInput) error {
	if input.TaskID != 0 {
		var tasks int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_tasks WHERE id=? AND space_id=?`, input.TaskID, spaceID).Scan(&tasks); err != nil {
			return err
		}
		if tasks != 1 {
			return errors.New("result task is not in this space")
		}
	}
	if input.WorkIntentID != 0 {
		var taskID int64
		err := tx.QueryRowContext(ctx, `SELECT work_intents.task_id FROM work_intents JOIN work_tasks ON work_tasks.id=work_intents.task_id WHERE work_intents.id=? AND work_tasks.space_id=?`, input.WorkIntentID, spaceID).Scan(&taskID)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("result worker attempt is not in this space")
		}
		if err != nil {
			return err
		}
		if input.TaskID != 0 && input.TaskID != taskID {
			return errors.New("result worker attempt belongs to another task")
		}
	}
	if input.AttemptID != 0 {
		var attempts int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempts JOIN messages ON messages.id=attempts.message_id WHERE attempts.id=? AND messages.space_id=?`, input.AttemptID, spaceID).Scan(&attempts); err != nil {
			return err
		}
		if attempts != 1 {
			return errors.New("result thread attempt is not in this space")
		}
	}
	return nil
}

func insertResult(ctx context.Context, tx *sql.Tx, spaceID int64, input ResultInput) (Result, error) {
	checksJSON, err := json.Marshal(append([]ResultCheck{}, input.Checks...))
	if err != nil {
		return Result{}, err
	}
	refsJSON, err := json.Marshal(append([]SourceRef{}, input.SourceRefs...))
	if err != nil {
		return Result{}, err
	}
	row, err := tx.ExecContext(ctx, `INSERT INTO results(space_id,kind,content,origin,artifact_host,artifact_path,revision,evidence_class,task_id,attempt_id,work_intent_id,checks_json,source_refs_json,produced_by,produced_at,candidate_sha) VALUES(?,?,?,?,?,?,1,?,?,?,?,?,?,?,?,?)`, spaceID, input.Kind, input.Content, input.Origin, input.ArtifactHost, input.ArtifactPath, input.EvidenceClass, input.TaskID, input.AttemptID, input.WorkIntentID, string(checksJSON), string(refsJSON), input.ProducedBy, input.ProducedAt, input.CandidateSHA)
	if err != nil {
		return Result{}, err
	}
	id, err := row.LastInsertId()
	if err != nil {
		return Result{}, err
	}
	return scanResult(tx.QueryRowContext(ctx, `SELECT `+resultColumns+` FROM results WHERE id=?`, id))
}

func (s *Store) addRichResult(ctx context.Context, space, requestID string, input ResultInput, legacyFingerprint bool) (Result, error) {
	var result Result
	if err := validateResultInput(space, requestID, input); err != nil {
		return result, err
	}
	var payload []byte
	var err error
	if legacyFingerprint {
		payload, err = json.Marshal([]string{input.Kind, input.Content, input.Origin, input.ArtifactHost, input.ArtifactPath})
	} else {
		payloadInput := input
		payloadInput.Checks = append([]ResultCheck{}, input.Checks...)
		payloadInput.SourceRefs = append([]SourceRef{}, input.SourceRefs...)
		payload, err = json.Marshal(payloadInput)
	}
	if err != nil {
		return result, err
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	input = normalizeResultInput(input)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return result, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "add-result", fingerprint); err != nil {
		return result, err
	}
	var existingID int64
	err = tx.QueryRowContext(ctx, `SELECT result_id FROM result_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existingID)
	if err == nil {
		result, err = scanResult(tx.QueryRowContext(ctx, `SELECT `+resultColumns+` FROM results WHERE id=?`, existingID))
		if err != nil {
			return result, err
		}
		return result, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	// A worker_report claims a worker attempt produced it. That claim is only
	// verifiable when the result binds to the positive task and worker intent
	// that produced it; unbound submissions must explicitly choose a
	// non-worker evidence class. The replay check above runs first so exact
	// retries keep returning their original immutable outcome.
	if input.EvidenceClass == "worker_report" && (input.TaskID <= 0 || input.WorkIntentID <= 0) {
		return result, errors.New("worker_report results require a positive task_id and work_intent_id; independent evidence must use an explicit non-worker evidence class")
	}
	if err = validateResultLinks(ctx, tx, spaceID, input); err != nil {
		return result, err
	}
	result, err = insertResult(ctx, tx, spaceID, input)
	if err != nil {
		return result, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO result_requests(space_id,request_id,result_id) VALUES(?,?,?)`, spaceID, requestID, result.ID); err != nil {
		return result, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "result"); err != nil {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}

func (s *Store) AddRichResult(ctx context.Context, space, requestID string, input ResultInput) (Result, error) {
	return s.addRichResult(ctx, space, requestID, input, false)
}

func (s *Store) AddResult(ctx context.Context, space, requestID, kind, content, origin, artifactHost, artifactPath string) (Result, error) {
	return s.addRichResult(ctx, space, requestID, ResultInput{Kind: kind, Content: content, Origin: origin, ArtifactHost: artifactHost, ArtifactPath: artifactPath, EvidenceClass: "operator_report"}, true)
}

func resultProjectionBytes(result Result) int {
	encoded, err := json.Marshal(result)
	if err != nil {
		return len(result.Content) + len(result.Origin) + len(result.ArtifactHost) + len(result.ArtifactPath)
	}
	return len(encoded)
}

func (s *Store) InspectResultInSpace(ctx context.Context, space string, id int64) (Result, error) {
	var result Result
	if !validSpace(space) {
		return result, errors.New("valid space is required")
	}
	if id <= 0 {
		return result, errors.New("result ID is required")
	}
	result, err := scanResult(s.db.QueryRowContext(ctx, `SELECT `+resultColumns+` FROM results JOIN spaces ON spaces.id=results.space_id WHERE spaces.name=? AND results.id=?`, space, id))
	if errors.Is(err, sql.ErrNoRows) {
		return result, errors.New("result not found")
	}
	return result, err
}

func (s *Store) ListResults(ctx context.Context, space string) ([]Result, error) {
	results := []Result{}
	if !validSpace(space) {
		return results, errors.New("valid space is required")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+resultColumns+` FROM results JOIN spaces ON spaces.id=results.space_id WHERE spaces.name=? ORDER BY results.id DESC LIMIT 101`, space)
	if err != nil {
		return results, err
	}
	defer rows.Close()
	totalBytes := 0
	for rows.Next() {
		result, scanErr := scanResult(rows)
		if scanErr != nil {
			return results, scanErr
		}
		totalBytes += resultProjectionBytes(result)
		if totalBytes > 2*1024*1024 {
			return results, errors.New("result projection exceeds 2 MiB; narrow it with a view")
		}
		results = append(results, result)
	}
	if err = rows.Err(); err != nil {
		return results, err
	}
	if len(results) > 100 {
		return results, errors.New("result projection exceeds 100 results; narrow it with a view")
	}
	return results, nil
}
