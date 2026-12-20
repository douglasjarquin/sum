package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type SkillSource struct {
	Name              string `json:"name"`
	Root              string `json:"root"`
	RelativePath      string `json:"relative_path"`
	Location          string `json:"location,omitempty"`
	Revision          int64  `json:"revision"`
	Scope             string `json:"scope"`
	ContentHash       string `json:"content_hash,omitempty"`
	ContentHashStatus string `json:"content_hash_status,omitempty"`
	UpdatedBy         string `json:"updated_by,omitempty"`
	Origin            string `json:"origin,omitempty"`
	UpdatedAt         int64  `json:"updated_at,omitempty"`
	LastRequestID     string `json:"last_request_id,omitempty"`
}

type SkillWriteResult struct {
	ContentHash string
	Restore     func() error
}

const skillSourceColumns = `skill_sources.name,skill_sources.root,skill_sources.relative_path,skill_sources.revision,skill_sources.scope,skill_sources.content_hash,skill_sources.content_hash_status,skill_sources.updated_by,skill_sources.origin,skill_sources.updated_at,skill_sources.last_request_id`

func scanSkillSource(row interface{ Scan(...any) error }) (SkillSource, error) {
	var source SkillSource
	err := row.Scan(&source.Name, &source.Root, &source.RelativePath, &source.Revision, &source.Scope, &source.ContentHash, &source.ContentHashStatus, &source.UpdatedBy, &source.Origin, &source.UpdatedAt, &source.LastRequestID)
	if err == nil && source.Root != "" && source.RelativePath != "" {
		source.Location = filepath.Join(source.Root, source.RelativePath)
	}
	return source, err
}

func readSkillFileSnapshot(rootPath, relative string) (string, string, error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return "", "", err
	}
	defer root.Close()
	file, err := root.OpenFile(relative, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", errors.New("skill source is not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, 256*1024+1))
	if err != nil {
		return "", "", err
	}
	if len(data) > 256*1024 {
		return "", "", errors.New("skill source exceeds 256 KiB")
	}
	if !utf8.Valid(data) {
		return "", "", errors.New("skill source is not UTF-8")
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), string(data), nil
}

func hashSkillFile(rootPath, relative string) (string, error) {
	hash, _, err := readSkillFileSnapshot(rootPath, relative)
	return hash, err
}

func provenanceDefaults(updatedBy, origin string, updatedAt int64) (string, string, int64) {
	if updatedBy == "" {
		updatedBy = "local-user"
	}
	if origin == "" {
		origin = "host-command"
	}
	if updatedAt == 0 {
		updatedAt = time.Now().UnixMilli()
	}
	return updatedBy, origin, updatedAt
}

func (s *Store) SaveSkillSource(ctx context.Context, space, requestID, name, root, relative string, expectedRevision int64) (SkillSource, error) {
	return s.saveScopedSkillSource(ctx, space, requestID, name, root, relative, "project", expectedRevision, true)
}

func (s *Store) SaveScopedSkillSource(ctx context.Context, space, requestID, name, root, relative, scope string, expectedRevision int64) (SkillSource, error) {
	legacyFingerprint := scope == ""
	return s.saveScopedSkillSource(ctx, space, requestID, name, root, relative, scope, expectedRevision, legacyFingerprint)
}

func (s *Store) saveScopedSkillSource(ctx context.Context, space, requestID, name, root, relative, scope string, expectedRevision int64, legacyFingerprint bool) (SkillSource, error) {
	var source SkillSource
	if scope == "" {
		scope = "project"
	}
	if !validSpace(space) || requestID == "" || name == "" || len(name) > 128 || !filepath.IsAbs(root) || !filepath.IsLocal(relative) || relative == "." || expectedRevision < 0 || !validMemoryScope(scope) {
		return source, errors.New("invalid Skill source")
	}
	root = filepath.Clean(root)
	var payload []byte
	var err error
	if legacyFingerprint {
		payload, err = json.Marshal(struct {
			Name, Root, Relative string
			Revision             int64
		}{name, root, relative, expectedRevision})
	} else {
		payload, err = json.Marshal(struct {
			Name, Root, Relative, Scope string
			Revision                    int64
		}{name, root, relative, scope, expectedRevision})
	}
	if err != nil {
		return source, err
	}
	hash := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(hash[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return source, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return source, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "save-skill-source", fingerprint); err != nil {
		return source, err
	}
	var responseJSON string
	err = tx.QueryRowContext(ctx, `SELECT response_json FROM skill_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&responseJSON)
	if err == nil && responseJSON != "" {
		if err = json.Unmarshal([]byte(responseJSON), &source); err != nil {
			return source, err
		}
		return source, tx.Commit()
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return source, err
	}
	var projects int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects WHERE space_id=? AND root=?`, spaceID, root).Scan(&projects); err != nil {
		return source, err
	}
	if projects == 0 {
		return source, errors.New("Skill root is not a configured project in this space")
	}
	var current int64
	var currentScope string
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM skill_sources WHERE space_id=? AND name=?),0),COALESCE((SELECT scope FROM skill_sources WHERE space_id=? AND name=?),'')`, spaceID, name, spaceID, name).Scan(&current, &currentScope); err != nil {
		return source, err
	}
	if current != 0 && currentScope != scope {
		return source, errors.New("skill source scope cannot change")
	}
	if current != expectedRevision {
		return source, revisionConflict("skill source", expectedRevision, current)
	}
	contentHash, hashErr := hashSkillFile(root, relative)
	contentHashStatus := "computed"
	if hashErr != nil {
		contentHash = ""
		contentHashStatus = "unreadable"
	}
	now := time.Now().UnixMilli()
	source = SkillSource{Name: name, Root: root, RelativePath: relative, Location: filepath.Join(root, relative), Revision: current + 1, Scope: scope, ContentHash: contentHash, ContentHashStatus: contentHashStatus, UpdatedBy: "local-user", Origin: "save-skill-source", UpdatedAt: now, LastRequestID: requestID}
	if _, err = tx.ExecContext(ctx, `INSERT INTO skill_sources(space_id,name,root,relative_path,revision,scope,content_hash,content_hash_status,updated_by,origin,updated_at,last_request_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(space_id,name) DO UPDATE SET root=excluded.root,relative_path=excluded.relative_path,revision=excluded.revision,scope=excluded.scope,content_hash=excluded.content_hash,content_hash_status=excluded.content_hash_status,updated_by=excluded.updated_by,origin=excluded.origin,updated_at=excluded.updated_at,last_request_id=excluded.last_request_id`, spaceID, name, root, relative, source.Revision, source.Scope, source.ContentHash, source.ContentHashStatus, source.UpdatedBy, source.Origin, source.UpdatedAt, source.LastRequestID); err != nil {
		return source, err
	}
	response, err := json.Marshal(source)
	if err != nil {
		return source, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO skill_requests(space_id,request_id,name,root,relative_path,revision,response_json) VALUES(?,?,?,?,?,?,?)`, spaceID, requestID, name, root, relative, source.Revision, string(response)); err != nil {
		return source, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "skill-source"); err != nil {
		return source, err
	}
	if err = tx.Commit(); err != nil {
		return source, err
	}
	return source, nil
}

// EditSkillSource serializes the store half of a skill edit with the host's
// atomic file write. The write callback must fail unless the on-disk content
// hash still matches the caller's expected version.
func (s *Store) EditSkillSource(ctx context.Context, space, requestID, name, root, content, expectedVersion string, expectedRevision int64, updatedBy, origin string, updatedAt int64, write func(SkillSource) (SkillWriteResult, error)) (SkillSource, error) {
	var source SkillSource
	if !validSpace(space) || requestID == "" || name == "" || len(name) > 128 || len(content) > 256*1024 || !utf8.ValidString(content) || len(expectedVersion) != 64 || expectedRevision <= 0 || write == nil || len(updatedBy) > 1024 || len(origin) > 1024 {
		return source, errors.New("invalid skill edit")
	}
	if root != "" {
		if !filepath.IsAbs(root) {
			return source, errors.New("skill edit root must be absolute")
		}
		root = filepath.Clean(root)
	}
	payload, err := json.Marshal(struct {
		Name, Root, Content, Version string
		Revision                     int64
	}{name, root, content, expectedVersion, expectedRevision})
	if err != nil {
		return source, err
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return source, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return source, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "edit-skill", fingerprint); err != nil {
		return source, err
	}
	var responseJSON string
	err = tx.QueryRowContext(ctx, `SELECT response_json FROM skill_edit_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&responseJSON)
	if err == nil {
		if err = json.Unmarshal([]byte(responseJSON), &source); err != nil {
			return source, err
		}
		return source, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return source, err
	}
	source, err = scanSkillSource(tx.QueryRowContext(ctx, `SELECT `+skillSourceColumns+` FROM skill_sources WHERE space_id=? AND name=?`, spaceID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return source, errors.New("Skill source not found")
	}
	if err != nil {
		return source, err
	}
	if root != "" && root != source.Root {
		return source, errors.New("skill edit root does not match the registered project root")
	}
	var projects int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects WHERE space_id=? AND root=?`, spaceID, source.Root).Scan(&projects); err != nil {
		return source, err
	}
	if projects == 0 {
		return source, errors.New("Skill root is not a configured project in this space")
	}
	if source.Revision != expectedRevision {
		return source, revisionConflict("skill source", expectedRevision, source.Revision)
	}
	writeResult, err := write(source)
	if err != nil {
		return source, err
	}
	restoreOnError := func(err error) (SkillSource, error) {
		if writeResult.Restore == nil {
			return source, err
		}
		if restoreErr := writeResult.Restore(); restoreErr != nil {
			return source, errors.Join(err, fmt.Errorf("restore skill source file: %w", restoreErr))
		}
		return source, err
	}
	updatedBy, origin, updatedAt = provenanceDefaults(updatedBy, origin, updatedAt)
	source.Revision++
	source.ContentHash = writeResult.ContentHash
	source.ContentHashStatus = "computed"
	source.UpdatedBy = updatedBy
	source.Origin = origin
	source.UpdatedAt = updatedAt
	source.LastRequestID = requestID
	updated, err := tx.ExecContext(ctx, `UPDATE skill_sources SET revision=?,content_hash=?,content_hash_status=?,updated_by=?,origin=?,updated_at=?,last_request_id=? WHERE space_id=? AND name=? AND revision=?`, source.Revision, source.ContentHash, source.ContentHashStatus, source.UpdatedBy, source.Origin, source.UpdatedAt, source.LastRequestID, spaceID, name, expectedRevision)
	if err != nil {
		return restoreOnError(err)
	}
	affected, err := updated.RowsAffected()
	if err != nil {
		return restoreOnError(err)
	}
	if affected != 1 {
		return restoreOnError(revisionConflict("skill source", expectedRevision, source.Revision-1))
	}
	response, err := json.Marshal(source)
	if err != nil {
		return restoreOnError(err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO skill_edit_requests(space_id,request_id,response_json) VALUES(?,?,?)`, spaceID, requestID, string(response)); err != nil {
		return restoreOnError(err)
	}
	if err = appendUpdate(ctx, tx, spaceID, "skill-source"); err != nil {
		return restoreOnError(err)
	}
	if err = tx.Commit(); err != nil {
		return restoreOnError(err)
	}
	return source, nil
}

func (s *Store) SkillSources(ctx context.Context, space string) ([]SkillSource, error) {
	return s.SkillSourcesForProject(ctx, space, "")
}

// SkillSourcesForProject lists effective project skill sources. An optional
// project root narrows the list to sources registered exactly at that root.
func (s *Store) SkillSourcesForProject(ctx context.Context, space, projectRoot string) ([]SkillSource, error) {
	if projectRoot != "" {
		if !filepath.IsAbs(projectRoot) {
			return nil, errors.New("project filter requires an absolute root")
		}
		projectRoot = filepath.Clean(projectRoot)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+skillSourceColumns+` FROM skill_sources JOIN spaces ON spaces.id=skill_sources.space_id WHERE spaces.name=? AND (?='' OR skill_sources.scope='space' OR skill_sources.root=?) AND EXISTS (SELECT 1 FROM projects WHERE projects.space_id=skill_sources.space_id AND projects.root=skill_sources.root) ORDER BY skill_sources.name`, space, projectRoot, projectRoot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SkillSource{}
	for rows.Next() {
		var item SkillSource
		if item, err = scanSkillSource(rows); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
