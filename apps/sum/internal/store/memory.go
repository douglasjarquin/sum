package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

var ErrStale = errors.New("decision or memory revision is stale")
var ErrAuthority = errors.New("current authority is required")

// RevisionConflictError names the exact optimistic-concurrency mismatch while
// remaining compatible with the established ErrStale sentinel.
type RevisionConflictError struct {
	Resource string
	Expected int64
	Current  int64
}

func (e *RevisionConflictError) Error() string {
	return fmt.Sprintf("%s revision conflict: expected %d, current %d", e.Resource, e.Expected, e.Current)
}
func (e *RevisionConflictError) Is(target error) bool { return target == ErrStale }

// ContentConflictError names the exact content-hash mismatch that refused an
// optimistic file edit while remaining compatible with ErrStale.
type ContentConflictError struct {
	Resource        string
	ExpectedVersion string
	CurrentVersion  string
}

func (e *ContentConflictError) Error() string {
	return fmt.Sprintf("%s content conflict: expected version %s, current version %s", e.Resource, e.ExpectedVersion, e.CurrentVersion)
}
func (e *ContentConflictError) Is(target error) bool { return target == ErrStale }

func revisionConflict(resource string, expected, current int64) error {
	return &RevisionConflictError{Resource: resource, Expected: expected, Current: current}
}

type Decision struct {
	ID             int64  `json:"id"`
	Revision       int64  `json:"revision"`
	TargetRevision int64  `json:"target_revision"`
	Name           string `json:"name"`
	Content        string `json:"content"`
	State          string `json:"state"`
}

type Memory struct {
	Name          string `json:"name"`
	Content       string `json:"content"`
	Revision      int64  `json:"revision"`
	Scope         string `json:"scope"`
	ProjectRoot   string `json:"project_root,omitempty"`
	Location      string `json:"location,omitempty"`
	ContentHash   string `json:"content_hash,omitempty"`
	UpdatedBy     string `json:"updated_by,omitempty"`
	Origin        string `json:"origin,omitempty"`
	UpdatedAt     int64  `json:"updated_at,omitempty"`
	LastRequestID string `json:"last_request_id,omitempty"`
}

const memoryColumns = `memory.name,memory.content,memory.revision,memory.scope,memory.project_root,memory.location,memory.content_hash,memory.updated_by,memory.origin,memory.updated_at,memory.last_request_id`

func scanMemory(row interface{ Scan(...any) error }) (Memory, error) {
	var m Memory
	err := row.Scan(&m.Name, &m.Content, &m.Revision, &m.Scope, &m.ProjectRoot, &m.Location, &m.ContentHash, &m.UpdatedBy, &m.Origin, &m.UpdatedAt, &m.LastRequestID)
	return m, err
}

func memoryContentHash(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

func validMemoryScope(scope string) bool { return scope == "space" || scope == "project" }

func validateMemoryTarget(scope, projectRoot string) (string, error) {
	if !validMemoryScope(scope) {
		return "", errors.New("memory scope must be space or project")
	}
	if scope == "space" {
		if projectRoot != "" {
			return "", errors.New("space-scoped memory cannot carry a project root")
		}
		return "", nil
	}
	if !filepath.IsAbs(projectRoot) {
		return "", errors.New("project-scoped memory requires an absolute project root")
	}
	return filepath.Clean(projectRoot), nil
}

func (s *Store) ProposeMemory(ctx context.Context, space, requestID, name, content string, targetRevision int64) (Decision, error) {
	var d Decision
	if !validSpace(space) || requestID == "" || name == "" || len(name) > 128 || len(content) > 64*1024 || targetRevision < 0 {
		return d, errors.New("valid space, request ID, bounded Memory and nonnegative revision required")
	}
	payload, err := json.Marshal(struct {
		Name     string
		Content  string
		Revision int64
	}{name, content, targetRevision})
	if err != nil {
		return d, err
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return d, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return d, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "propose-memory", fingerprint); err != nil {
		return d, err
	}
	var existing string
	var decisionID int64
	err = tx.QueryRowContext(ctx, `SELECT fingerprint,decision_id FROM decision_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existing, &decisionID)
	if err == nil {
		if existing != fingerprint {
			return d, ErrConflict
		}
		if err = tx.Commit(); err != nil {
			return d, err
		}
		return Decision{ID: decisionID, Revision: 1, TargetRevision: targetRevision, Name: name, Content: content, State: "pending"}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM memory WHERE space_id=? AND name=? AND scope='space' AND project_root=''`, spaceID, name).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	if current != targetRevision {
		return d, revisionConflict("memory", targetRevision, current)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO decisions(space_id,name,content,target_revision,revision,state) VALUES(?,?,?,?,1,'pending')`, spaceID, name, content, targetRevision)
	if err != nil {
		return d, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return d, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO decision_requests(space_id,request_id,fingerprint,decision_id) VALUES(?,?,?,?)`, spaceID, requestID, fingerprint, id); err != nil {
		return d, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "decision"); err != nil {
		return d, err
	}
	if err = tx.Commit(); err != nil {
		return d, err
	}
	return Decision{ID: id, Revision: 1, TargetRevision: targetRevision, Name: name, Content: content, State: "pending"}, nil
}

func (s *Store) AcceptMemory(ctx context.Context, space string, id, decisionRevision, targetRevision int64, authorized bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !authorized {
		return ErrAuthority
	}
	var d Decision
	var spaceID int64
	err = tx.QueryRowContext(ctx, `SELECT decisions.space_id,decisions.name,decisions.content,decisions.target_revision,decisions.revision,decisions.state FROM decisions JOIN spaces ON spaces.id=decisions.space_id WHERE decisions.id=? AND spaces.name=?`, id, space).Scan(&spaceID, &d.Name, &d.Content, &d.TargetRevision, &d.Revision, &d.State)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	if d.State != "pending" || d.Revision != decisionRevision || d.TargetRevision != targetRevision {
		return ErrStale
	}
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM memory WHERE space_id=? AND name=? AND scope='space' AND project_root=''`, spaceID, d.Name).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if current != targetRevision {
		return revisionConflict("memory", targetRevision, current)
	}
	var requestID string
	_ = tx.QueryRowContext(ctx, `SELECT request_id FROM decision_requests WHERE space_id=? AND decision_id=?`, spaceID, id).Scan(&requestID)
	now := time.Now().UnixMilli()
	if _, err = tx.ExecContext(ctx, `INSERT INTO memory(space_id,name,scope,project_root,location,content,revision,content_hash,updated_by,origin,updated_at,last_request_id) VALUES(?,?,'space','','',?,?,?,?,?,?,?) ON CONFLICT(space_id,name,scope,project_root) DO UPDATE SET content=excluded.content,revision=excluded.revision,content_hash=excluded.content_hash,updated_by=excluded.updated_by,origin=excluded.origin,updated_at=excluded.updated_at,last_request_id=excluded.last_request_id`, spaceID, d.Name, d.Content, current+1, memoryContentHash(d.Content), "local-user", "memory-decision", now, requestID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE decisions SET state='accepted',revision=revision+1 WHERE id=?`, id); err != nil {
		return err
	}
	if err = appendUpdate(ctx, tx, spaceID, "memory"); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit decision: %w", err)
	}
	return nil
}

// EditMemory directly applies one scoped Memory write with request-ID
// idempotency, exact project-root authorization, and optimistic concurrency.
func (s *Store) EditMemory(ctx context.Context, space, requestID, name, content, scope, projectRoot string, expectedRevision int64, updatedBy, origin string, updatedAt int64) (Memory, error) {
	var result Memory
	projectRoot, err := validateMemoryTarget(scope, projectRoot)
	if err == nil && (!validSpace(space) || requestID == "" || name == "" || len(name) > 128 || len(content) > 64*1024 || expectedRevision < 0 || len(updatedBy) > 1024 || len(origin) > 1024) {
		err = errors.New("invalid memory edit")
	}
	if err != nil {
		return result, err
	}
	if updatedBy == "" {
		updatedBy = "local-user"
	}
	if origin == "" {
		origin = "host-command"
	}
	if updatedAt == 0 {
		updatedAt = time.Now().UnixMilli()
	}
	payload, err := json.Marshal(struct {
		Name, Content, Scope, ProjectRoot string
		Revision                          int64
	}{name, content, scope, projectRoot, expectedRevision})
	if err != nil {
		return result, err
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return result, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "edit-memory", fingerprint); err != nil {
		return result, err
	}
	var responseJSON string
	err = tx.QueryRowContext(ctx, `SELECT response_json FROM memory_edit_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&responseJSON)
	if err == nil {
		if err = json.Unmarshal([]byte(responseJSON), &result); err != nil {
			return result, err
		}
		return result, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if scope == "project" {
		var projects int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects WHERE space_id=? AND root=?`, spaceID, projectRoot).Scan(&projects); err != nil {
			return result, err
		}
		if projects == 0 {
			return result, errors.New("project-scoped memory root is not a configured project in this space")
		}
	}
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM memory WHERE space_id=? AND name=? AND scope=? AND project_root=?`, spaceID, name, scope, projectRoot).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		current = 0
	}
	if current != expectedRevision {
		return result, revisionConflict("memory", expectedRevision, current)
	}
	result = Memory{Name: name, Content: content, Revision: current + 1, Scope: scope, ProjectRoot: projectRoot, Location: projectRoot, ContentHash: memoryContentHash(content), UpdatedBy: updatedBy, Origin: origin, UpdatedAt: updatedAt, LastRequestID: requestID}
	if _, err = tx.ExecContext(ctx, `INSERT INTO memory(space_id,name,scope,project_root,location,content,revision,content_hash,updated_by,origin,updated_at,last_request_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(space_id,name,scope,project_root) DO UPDATE SET location=excluded.location,content=excluded.content,revision=excluded.revision,content_hash=excluded.content_hash,updated_by=excluded.updated_by,origin=excluded.origin,updated_at=excluded.updated_at,last_request_id=excluded.last_request_id`, spaceID, name, scope, projectRoot, result.Location, content, result.Revision, result.ContentHash, updatedBy, origin, updatedAt, requestID); err != nil {
		return result, err
	}
	response, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO memory_edit_requests(space_id,request_id,response_json) VALUES(?,?,?)`, spaceID, requestID, string(response)); err != nil {
		return result, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "memory"); err != nil {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	return result, nil
}

func appendUpdate(ctx context.Context, tx *sql.Tx, spaceID int64, kind string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE threads SET revision=revision+1 WHERE space_id=?`, spaceID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO updates(space_id,sequence,kind) SELECT ?,COALESCE(MAX(sequence),0)+1,? FROM updates WHERE space_id=?`, spaceID, kind, spaceID)
	return err
}

func (s *Store) InspectMemory(ctx context.Context, space, name, scope, projectRoot string) (Memory, error) {
	var m Memory
	projectRoot, err := validateMemoryTarget(scope, projectRoot)
	if err != nil {
		return m, err
	}
	m, err = scanMemory(s.db.QueryRowContext(ctx, `SELECT `+memoryColumns+` FROM memory JOIN spaces ON spaces.id=memory.space_id WHERE spaces.name=? AND memory.name=? AND memory.scope=? AND memory.project_root=? AND (memory.scope='space' OR EXISTS (SELECT 1 FROM projects WHERE projects.space_id=memory.space_id AND projects.root=memory.project_root))`, space, name, scope, projectRoot))
	if errors.Is(err, sql.ErrNoRows) {
		return m, errors.New("memory not found")
	}
	return m, err
}

func (s *Store) ReadMemory(ctx context.Context, space, name string) (Memory, error) {
	return s.InspectMemory(ctx, space, name, "space", "")
}

// MemorySources lists effective Memory for a space. A project filter includes
// inherited space-scoped rows plus rows bound exactly to that project root.
func (s *Store) MemorySources(ctx context.Context, space, projectRoot string) ([]Memory, error) {
	if projectRoot != "" {
		if !filepath.IsAbs(projectRoot) {
			return nil, errors.New("project filter requires an absolute root")
		}
		projectRoot = filepath.Clean(projectRoot)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+memoryColumns+` FROM memory JOIN spaces ON spaces.id=memory.space_id WHERE spaces.name=? AND (?='' OR memory.scope='space' OR memory.project_root=?) AND (memory.scope='space' OR EXISTS (SELECT 1 FROM projects WHERE projects.space_id=memory.space_id AND projects.root=memory.project_root)) ORDER BY memory.scope,memory.project_root,memory.name`, space, projectRoot, projectRoot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Memory{}
	for rows.Next() {
		var item Memory
		if item, err = scanMemory(rows); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
