package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

type Project struct {
	Name     string `json:"name"`
	Root     string `json:"root"`
	Revision int64  `json:"revision"`
}

func (s *Store) SaveProject(ctx context.Context, space, requestID, name, root string, expected int64) (Project, error) {
	var project Project
	if !validSpace(space) || requestID == "" || name == "" || len(name) > 128 || !filepath.IsAbs(root) || expected < 0 {
		return project, errors.New("invalid project")
	}
	root = filepath.Clean(root)
	payload, err := json.Marshal(struct {
		Name, Root string
		Revision   int64
	}{name, root, expected})
	if err != nil {
		return project, err
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return project, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return project, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "save-project", fingerprint); err != nil {
		return project, err
	}
	err = tx.QueryRowContext(ctx, `SELECT name,root,revision FROM project_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&project.Name, &project.Root, &project.Revision)
	if err == nil {
		return project, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return project, err
	}
	opened, err := os.OpenRoot(root)
	if err != nil {
		return project, err
	}
	if err = opened.Close(); err != nil {
		return project, err
	}
	var current int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM projects WHERE space_id=? AND name=?),0)`, spaceID, name).Scan(&current); err != nil {
		return project, err
	}
	if current != expected {
		return project, ErrStale
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO projects(space_id,name,root,revision) VALUES(?,?,?,?) ON CONFLICT(space_id,name) DO UPDATE SET root=excluded.root,revision=excluded.revision`, spaceID, name, root, current+1); err != nil {
		return project, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO project_requests(space_id,request_id,name,root,revision) VALUES(?,?,?,?,?)`, spaceID, requestID, name, root, current+1); err != nil {
		return project, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "project"); err != nil {
		return project, err
	}
	if err = tx.Commit(); err != nil {
		return project, err
	}
	return Project{Name: name, Root: root, Revision: current + 1}, nil
}

func (s *Store) Projects(ctx context.Context, space string) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT projects.name,projects.root,projects.revision FROM projects JOIN spaces ON spaces.id=projects.space_id WHERE spaces.name=? ORDER BY projects.name`, space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Project{}
	for rows.Next() {
		var p Project
		if err = rows.Scan(&p.Name, &p.Root, &p.Revision); err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}
