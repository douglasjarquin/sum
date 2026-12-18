package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"
)

const (
	ServedSourceAvailable = "available"
	ServedSourceDelivered = "delivered"
)

// ServedSource is the immutable revision identity and content snapshot of one
// Memory or Skill source made available to a Thread or worker attempt. Worker
// rows distinguish preparation from actual delivery; only a successful HC
// handoff may move them to delivered.
type ServedSource struct {
	SourceType    string `json:"source_type"`
	Name          string `json:"name"`
	Scope         string `json:"scope"`
	ProjectRoot   string `json:"project_root,omitempty"`
	Location      string `json:"location,omitempty"`
	Revision      int64  `json:"revision"`
	ContentHash   string `json:"content_hash,omitempty"`
	Content       string `json:"content,omitempty"`
	ServedAt      int64  `json:"served_at"`
	DeliveryState string `json:"delivery_state"`
	DeliveredAt   int64  `json:"delivered_at,omitempty"`
	HandoffRef    string `json:"handoff_ref,omitempty"`
}

func validServedTarget(attemptID, taskID, workIntentID int64) bool {
	thread := attemptID > 0 && taskID == 0 && workIntentID == 0
	work := attemptID == 0 && taskID > 0 && workIntentID > 0
	return thread != work
}

func validateServedTarget(ctx context.Context, tx *sql.Tx, spaceID int64, attemptID, taskID, workIntentID int64) error {
	if attemptID != 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempts JOIN messages ON messages.id=attempts.message_id WHERE attempts.id=? AND messages.space_id=?`, attemptID, spaceID).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return errors.New("served-source thread attempt is not in this space")
		}
		return nil
	}
	var intentTask int64
	err := tx.QueryRowContext(ctx, `SELECT work_intents.task_id FROM work_intents JOIN work_tasks ON work_tasks.id=work_intents.task_id WHERE work_intents.id=? AND work_tasks.space_id=?`, workIntentID, spaceID).Scan(&intentTask)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("served-source worker attempt is not in this space")
	}
	if err != nil {
		return err
	}
	if intentTask != taskID {
		return errors.New("served-source worker attempt belongs to another task")
	}
	return nil
}

func validDeliveryState(state string) bool {
	return state == ServedSourceAvailable || state == ServedSourceDelivered
}

func normalizeServedSnapshot(source ServedSource) (ServedSource, error) {
	if source.SourceType != "memory" && source.SourceType != "skill" {
		return source, errors.New("invalid served source type")
	}
	if source.Name == "" || len(source.Name) > 128 || source.Revision <= 0 || !validMemoryScope(source.Scope) || source.ServedAt <= 0 {
		return source, errors.New("invalid served source identity")
	}
	if !validDeliveryState(source.DeliveryState) {
		return source, errors.New("invalid served source delivery state")
	}
	if len(source.HandoffRef) > 1024 {
		return source, errors.New("invalid served source handoff reference")
	}
	for _, r := range source.HandoffRef {
		if r < 0x20 || r == 0x7f {
			return source, errors.New("invalid served source handoff reference")
		}
	}
	limit := 64 * 1024
	if source.SourceType == "skill" {
		limit = 256 * 1024
	}
	if len(source.Content) > limit {
		return source, errors.New("served source content exceeds its immutable bound")
	}
	if source.ContentHash == "" && source.Content != "" {
		source.ContentHash = memoryContentHash(source.Content)
	}
	if source.Scope == "space" {
		source.ProjectRoot = ""
	} else if !filepath.IsAbs(source.ProjectRoot) {
		return source, errors.New("served project scope requires an absolute project root")
	} else {
		source.ProjectRoot = filepath.Clean(source.ProjectRoot)
	}
	return source, nil
}

func insertServedSource(ctx context.Context, tx *sql.Tx, spaceID, attemptID, taskID, workIntentID int64, source ServedSource) error {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO attempt_served_sources(space_id,attempt_id,task_id,work_intent_id,source_type,name,scope,project_root,location,revision,content_hash,content,served_at,delivery_state,delivered_at,handoff_ref) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, spaceID, attemptID, taskID, workIntentID, source.SourceType, source.Name, source.Scope, source.ProjectRoot, source.Location, source.Revision, source.ContentHash, source.Content, source.ServedAt, source.DeliveryState, source.DeliveredAt, source.HandoffRef); err != nil {
		return err
	}
	var revision, deliveredAt int64
	var hash, location, content, state, handoff string
	err := tx.QueryRowContext(ctx, `SELECT revision,content_hash,location,content,delivery_state,delivered_at,handoff_ref FROM attempt_served_sources WHERE attempt_id=? AND task_id=? AND work_intent_id=? AND source_type=? AND name=? AND scope=? AND project_root=?`, attemptID, taskID, workIntentID, source.SourceType, source.Name, source.Scope, source.ProjectRoot).Scan(&revision, &hash, &location, &content, &state, &deliveredAt, &handoff)
	if err != nil {
		return err
	}
	if revision != source.Revision || hash != source.ContentHash || location != source.Location || content != source.Content || handoff != source.HandoffRef {
		return errors.New("conflicting served-source revision for attempt")
	}
	if state == ServedSourceDelivered && source.DeliveryState == ServedSourceAvailable {
		return errors.New("conflicting served-source delivery state for attempt")
	}
	if state == source.DeliveryState && deliveredAt != source.DeliveredAt {
		return errors.New("conflicting served-source delivery time for attempt")
	}
	return nil
}

// RecordServedSnapshots durably records exact immutable source snapshots for
// one Thread attempt (attemptID) or one worker attempt (taskID/workIntentID).
func (s *Store) RecordServedSnapshots(ctx context.Context, space string, attemptID, taskID, workIntentID int64, sources []ServedSource, deliveryState, handoffRef string, servedAt int64) error {
	if !validSpace(space) || !validServedTarget(attemptID, taskID, workIntentID) || len(sources) > 512 || !validDeliveryState(deliveryState) {
		return errors.New("invalid served-source record")
	}
	if servedAt == 0 {
		servedAt = time.Now().UnixMilli()
	}
	deliveredAt := int64(0)
	if deliveryState == ServedSourceDelivered {
		deliveredAt = servedAt
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return err
	}
	if err = validateServedTarget(ctx, tx, spaceID, attemptID, taskID, workIntentID); err != nil {
		return err
	}
	for _, item := range sources {
		item.DeliveryState = deliveryState
		item.HandoffRef = handoffRef
		item.ServedAt = servedAt
		item.DeliveredAt = deliveredAt
		normalized, normalizeErr := normalizeServedSnapshot(item)
		if normalizeErr != nil {
			return normalizeErr
		}
		if err = insertServedSource(ctx, tx, spaceID, attemptID, taskID, workIntentID, normalized); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func scanServedSource(row interface{ Scan(...any) error }) (ServedSource, error) {
	var source ServedSource
	err := row.Scan(&source.SourceType, &source.Name, &source.Scope, &source.ProjectRoot, &source.Location, &source.Revision, &source.ContentHash, &source.Content, &source.ServedAt, &source.DeliveryState, &source.DeliveredAt, &source.HandoffRef)
	return source, err
}

const servedSourceColumns = `attempt_served_sources.source_type,attempt_served_sources.name,attempt_served_sources.scope,attempt_served_sources.project_root,attempt_served_sources.location,attempt_served_sources.revision,attempt_served_sources.content_hash,attempt_served_sources.content,attempt_served_sources.served_at,attempt_served_sources.delivery_state,attempt_served_sources.delivered_at,attempt_served_sources.handoff_ref`

// RetrieveWorkerServedSources is the explicit worker retrieval boundary. It
// returns the immutable snapshots and, when a nonempty handoff exists, proves
// retrieval by marking exactly that prepared handoff delivered in the same
// transaction. Passive inspection remains read-only. Retrieval is fail-closed:
// the worker attempt must be in a proven launched state (never unstarted,
// nonstart, rejected, or lost) and the caller must supply the exact handoff
// reference that was passed to the launched worker, so a nonstarted or
// unrelated caller cannot manufacture delivered provenance.
func (s *Store) RetrieveWorkerServedSources(ctx context.Context, space string, taskID, workIntentID int64, handoffProof string, retrievedAt int64) ([]ServedSource, error) {
	result := []ServedSource{}
	if !validSpace(space) || taskID <= 0 || workIntentID <= 0 || retrievedAt <= 0 || len(handoffProof) > 1024 {
		return result, errors.New("invalid served-source retrieval")
	}
	for _, r := range handoffProof {
		if r < 0x20 || r == 0x7f {
			return result, errors.New("invalid served-source retrieval")
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return result, err
	}
	if err = validateServedTarget(ctx, tx, spaceID, 0, taskID, workIntentID); err != nil {
		return result, err
	}
	var intentState string
	if err = tx.QueryRowContext(ctx, `SELECT state FROM work_intents WHERE id=?`, workIntentID).Scan(&intentState); err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+servedSourceColumns+` FROM attempt_served_sources WHERE task_id=? AND work_intent_id=? ORDER BY source_type,name,scope,project_root`, taskID, workIntentID)
	if err != nil {
		return result, err
	}
	for rows.Next() {
		source, scanErr := scanServedSource(rows)
		if scanErr != nil {
			rows.Close()
			return result, scanErr
		}
		result = append(result, source)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	rows.Close()
	if len(result) != 0 {
		// Validation failures return no rows at all: a caller must never
		// consume snapshots that failed the handoff proof, the launched-state
		// requirement, or the consistency check.
		handoffRef := result[0].HandoffRef
		if handoffRef == "" {
			return nil, errors.New("worker knowledge handoff has no immutable reference")
		}
		for _, source := range result {
			if source.HandoffRef != handoffRef {
				return nil, errors.New("worker knowledge handoff reference is inconsistent")
			}
		}
		if intentState != "started" {
			return nil, errors.New("served-source retrieval requires a launched worker attempt")
		}
		if handoffProof == "" || handoffProof != handoffRef {
			return nil, errors.New("served-source retrieval does not prove the immutable handoff")
		}
		if err = markWorkerServedDelivery(ctx, tx, taskID, workIntentID, handoffRef, int64(len(result)), retrievedAt); err != nil {
			return nil, err
		}
		for index := range result {
			result[index].DeliveryState = ServedSourceDelivered
			if result[index].DeliveredAt == 0 {
				result[index].DeliveredAt = retrievedAt
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func preparedWorkerServedHandoff(ctx context.Context, tx *sql.Tx, taskID, workIntentID int64) (string, int64, error) {
	var count int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempt_served_sources WHERE task_id=? AND work_intent_id=?`, taskID, workIntentID).Scan(&count); err != nil {
		return "", 0, err
	}
	if count == 0 {
		return "", 0, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT handoff_ref FROM attempt_served_sources WHERE task_id=? AND work_intent_id=?`, taskID, workIntentID)
	if err != nil {
		return "", 0, err
	}
	refs := []string{}
	for rows.Next() {
		var ref string
		if err = rows.Scan(&ref); err != nil {
			rows.Close()
			return "", 0, err
		}
		refs = append(refs, ref)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return "", 0, err
	}
	if err = rows.Close(); err != nil {
		return "", 0, err
	}
	if len(refs) != 1 || refs[0] == "" {
		return "", 0, errors.New("prepared worker knowledge handoff reference is inconsistent")
	}
	return refs[0], count, nil
}

func markWorkerServedDelivery(ctx context.Context, tx *sql.Tx, taskID, workIntentID int64, handoffRef string, expectedCount int64, deliveredAt int64) error {
	if expectedCount < 0 || (expectedCount != 0 && handoffRef == "") || deliveredAt <= 0 {
		return errors.New("served-source delivery proof is invalid")
	}
	var count int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempt_served_sources WHERE task_id=? AND work_intent_id=?`, taskID, workIntentID).Scan(&count); err != nil {
		return err
	}
	if count != expectedCount {
		return errors.New("served-source delivery proof does not match the prepared handoff")
	}
	if count == 0 {
		return nil
	}
	var mismatched int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM attempt_served_sources WHERE task_id=? AND work_intent_id=? AND (handoff_ref<>? OR delivery_state NOT IN ('available','delivered'))`, taskID, workIntentID, handoffRef).Scan(&mismatched); err != nil {
		return err
	}
	if mismatched != 0 {
		return errors.New("served-source delivery proof does not match the prepared handoff")
	}
	result, err := tx.ExecContext(ctx, `UPDATE attempt_served_sources SET delivery_state='delivered',delivered_at=CASE WHEN delivered_at=0 THEN ? ELSE delivered_at END WHERE task_id=? AND work_intent_id=? AND handoff_ref=?`, deliveredAt, taskID, workIntentID, handoffRef)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != count {
		return errors.New("served-source delivery proof does not match the prepared handoff")
	}
	return nil
}

// ServedSources inspects the durable source revisions for one Thread or worker attempt.
func (s *Store) ServedSources(ctx context.Context, space string, attemptID, taskID, workIntentID int64) ([]ServedSource, error) {
	result := []ServedSource{}
	if !validSpace(space) || !validServedTarget(attemptID, taskID, workIntentID) {
		return result, errors.New("invalid served-source query")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_served_sources.source_type,attempt_served_sources.name,attempt_served_sources.scope,attempt_served_sources.project_root,attempt_served_sources.location,attempt_served_sources.revision,attempt_served_sources.content_hash,attempt_served_sources.content,attempt_served_sources.served_at,attempt_served_sources.delivery_state,attempt_served_sources.delivered_at,attempt_served_sources.handoff_ref FROM attempt_served_sources JOIN spaces ON spaces.id=attempt_served_sources.space_id WHERE spaces.name=? AND attempt_served_sources.attempt_id=? AND attempt_served_sources.task_id=? AND attempt_served_sources.work_intent_id=? ORDER BY attempt_served_sources.source_type,attempt_served_sources.name,attempt_served_sources.scope,attempt_served_sources.project_root`, space, attemptID, taskID, workIntentID)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var source ServedSource
		if err = rows.Scan(&source.SourceType, &source.Name, &source.Scope, &source.ProjectRoot, &source.Location, &source.Revision, &source.ContentHash, &source.Content, &source.ServedAt, &source.DeliveryState, &source.DeliveredAt, &source.HandoffRef); err != nil {
			return result, err
		}
		result = append(result, source)
	}
	return result, rows.Err()
}
