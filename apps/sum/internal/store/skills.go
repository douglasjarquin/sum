package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
)

type SkillSource struct {
	Name         string `json:"name"`
	Root         string `json:"root"`
	RelativePath string `json:"relative_path"`
	Revision     int64  `json:"revision"`
}

func (s *Store) SaveSkillSource(ctx context.Context, space, requestID, name, root, relative string, expectedRevision int64) (SkillSource, error) {
	var source SkillSource
	if !validSpace(space) || requestID == "" || name == "" || len(name) > 128 || !filepath.IsAbs(root) || !filepath.IsLocal(relative) || relative == "." || expectedRevision < 0 {
		return source, errors.New("invalid Skill source")
	}
	root = filepath.Clean(root)
	payload, err := json.Marshal(struct {
		Name, Root, Relative string
		Revision             int64
	}{name, root, relative, expectedRevision})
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
	err = tx.QueryRowContext(ctx, `SELECT name,root,relative_path,revision FROM skill_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&source.Name, &source.Root, &source.RelativePath, &source.Revision)
	if err == nil {
		return source, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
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
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM skill_sources WHERE space_id=? AND name=?),0)`, spaceID, name).Scan(&current); err != nil {
		return source, err
	}
	if current != expectedRevision {
		return source, ErrStale
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO skill_sources(space_id,name,root,relative_path,revision) VALUES(?,?,?,?,?) ON CONFLICT(space_id,name) DO UPDATE SET root=excluded.root,relative_path=excluded.relative_path,revision=excluded.revision`, spaceID, name, root, relative, current+1); err != nil {
		return source, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO skill_requests(space_id,request_id,name,root,relative_path,revision) VALUES(?,?,?,?,?,?)`, spaceID, requestID, name, root, relative, current+1); err != nil {
		return source, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "skill-source"); err != nil {
		return source, err
	}
	if err = tx.Commit(); err != nil {
		return source, err
	}
	return SkillSource{Name: name, Root: root, RelativePath: relative, Revision: current + 1}, nil
}

func (s *Store) SkillSources(ctx context.Context, space string) ([]SkillSource, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT skill_sources.name,skill_sources.root,skill_sources.relative_path,skill_sources.revision FROM skill_sources JOIN spaces ON spaces.id=skill_sources.space_id WHERE spaces.name=? AND EXISTS (SELECT 1 FROM projects WHERE projects.space_id=skill_sources.space_id AND projects.root=skill_sources.root) ORDER BY skill_sources.name`, space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []SkillSource{}
	for rows.Next() {
		var item SkillSource
		if err = rows.Scan(&item.Name, &item.Root, &item.RelativePath, &item.Revision); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
