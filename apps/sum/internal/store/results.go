package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

type Result struct {
	ID           int64  `json:"id"`
	Kind         string `json:"kind"`
	Content      string `json:"content"`
	Origin       string `json:"origin"`
	ArtifactHost string `json:"artifact_host,omitempty"`
	ArtifactPath string `json:"artifact_path,omitempty"`
	Revision     int64  `json:"revision"`
}
type View struct {
	Name       string `json:"name"`
	KindFilter string `json:"kind_filter"`
	Revision   int64  `json:"revision"`
}

func validKind(kind string) bool { return kind == "text" || kind == "markdown" }

func (s *Store) AddResult(ctx context.Context, space, requestID, kind, content, origin, artifactHost, artifactPath string) (Result, error) {
	var r Result
	if !validSpace(space) || requestID == "" || origin == "" || len(origin) > 1024 || len(artifactHost) > 256 || len(artifactPath) > 4096 || !validKind(kind) || len(content) > 1024*1024 || ((artifactHost == "") != (artifactPath == "")) {
		return r, errors.New("invalid result")
	}
	payload, err := json.Marshal([]string{kind, content, origin, artifactHost, artifactPath})
	if err != nil {
		return r, err
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return r, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "add-result", fingerprint); err != nil {
		return r, err
	}
	var existingID int64
	err = tx.QueryRowContext(ctx, `SELECT result_id FROM result_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existingID)
	if err == nil {
		if err = tx.Commit(); err != nil {
			return r, err
		}
		return Result{ID: existingID, Kind: kind, Content: content, Origin: origin, ArtifactHost: artifactHost, ArtifactPath: artifactPath, Revision: 1}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO results(space_id,kind,content,origin,artifact_host,artifact_path,revision) VALUES(?,?,?,?,?,?,1)`, spaceID, kind, content, origin, artifactHost, artifactPath)
	if err != nil {
		return r, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return r, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO result_requests(space_id,request_id,result_id) VALUES(?,?,?)`, spaceID, requestID, id); err != nil {
		return r, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "result"); err != nil {
		return r, err
	}
	if err = tx.Commit(); err != nil {
		return r, err
	}
	return Result{ID: id, Kind: kind, Content: content, Origin: origin, ArtifactHost: artifactHost, ArtifactPath: artifactPath, Revision: 1}, nil
}

func (s *Store) InspectResult(ctx context.Context, id int64) (Result, error) {
	var result Result
	if id <= 0 {
		return result, errors.New("result ID is required")
	}
	err := s.db.QueryRowContext(ctx, `SELECT id,kind,content,origin,COALESCE(artifact_host,''),COALESCE(artifact_path,''),revision FROM results WHERE id=?`, id).Scan(&result.ID, &result.Kind, &result.Content, &result.Origin, &result.ArtifactHost, &result.ArtifactPath, &result.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return result, errors.New("result not found")
	}
	return result, err
}

func (s *Store) SaveView(ctx context.Context, space, requestID, name, kind string, expectedRevision int64) (View, error) {
	var view View
	if !validSpace(space) || requestID == "" || name == "" || len(name) > 128 || (kind != "" && !validKind(kind)) || expectedRevision < 0 {
		return view, errors.New("invalid view")
	}
	payload, err := json.Marshal(struct {
		Name     string
		Kind     string
		Revision int64
	}{name, kind, expectedRevision})
	if err != nil {
		return view, err
	}
	digest := sha256.Sum256(payload)
	fingerprint := hex.EncodeToString(digest[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return view, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return view, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "save-view", fingerprint); err != nil {
		return view, err
	}
	err = tx.QueryRowContext(ctx, `SELECT name,kind_filter,revision FROM view_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&view.Name, &view.KindFilter, &view.Revision)
	if err == nil {
		return view, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return view, err
	}
	var current int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM views WHERE space_id=? AND name=?),0)`, spaceID, name).Scan(&current); err != nil {
		return view, err
	}
	if current != expectedRevision {
		return view, ErrStale
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO views(space_id,name,kind_filter,revision) VALUES(?,?,?,?) ON CONFLICT(space_id,name) DO UPDATE SET kind_filter=excluded.kind_filter,revision=excluded.revision`, spaceID, name, kind, current+1); err != nil {
		return view, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO view_requests(space_id,request_id,name,kind_filter,revision) VALUES(?,?,?,?,?)`, spaceID, requestID, name, kind, current+1); err != nil {
		return view, err
	}
	if err = appendUpdate(ctx, tx, spaceID, "view"); err != nil {
		return view, err
	}
	if err = tx.Commit(); err != nil {
		return view, err
	}
	return View{Name: name, KindFilter: kind, Revision: current + 1}, nil
}

func (s *Store) OpenView(ctx context.Context, space, name string) (View, []Result, error) {
	var view View
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return view, nil, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, `SELECT views.name,views.kind_filter,views.revision FROM views JOIN spaces ON spaces.id=views.space_id WHERE spaces.name=? AND views.name=?`, space, name).Scan(&view.Name, &view.KindFilter, &view.Revision); err != nil {
		return view, nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT results.id,results.kind,results.content,results.origin,results.artifact_host,results.artifact_path,results.revision FROM results JOIN spaces ON spaces.id=results.space_id WHERE spaces.name=? AND (?='' OR results.kind=?) ORDER BY results.id LIMIT 101`, space, view.KindFilter, view.KindFilter)
	if err != nil {
		return view, nil, err
	}
	results := []Result{}
	totalBytes := 0
	for rows.Next() {
		var r Result
		if err = rows.Scan(&r.ID, &r.Kind, &r.Content, &r.Origin, &r.ArtifactHost, &r.ArtifactPath, &r.Revision); err != nil {
			rows.Close()
			return view, nil, err
		}
		totalBytes += len(r.Content) + len(r.Origin) + len(r.ArtifactHost) + len(r.ArtifactPath)
		if totalBytes > 2*1024*1024 {
			rows.Close()
			return view, nil, errors.New("view exceeds 2 MiB; narrow the filter")
		}
		results = append(results, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return view, nil, err
	}
	if err = rows.Close(); err != nil {
		return view, nil, err
	}
	if len(results) > 100 {
		return view, nil, errors.New("view exceeds 100 results; narrow the filter")
	}
	return view, results, tx.Commit()
}
