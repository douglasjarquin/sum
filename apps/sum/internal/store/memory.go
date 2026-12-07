package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

var ErrStale = errors.New("decision or memory revision is stale")
var ErrAuthority = errors.New("current authority is required")

type Decision struct {
	ID             int64  `json:"id"`
	Revision       int64  `json:"revision"`
	TargetRevision int64  `json:"target_revision"`
	Name           string `json:"name"`
	Content        string `json:"content"`
	State          string `json:"state"`
}

type Memory struct {
	Name     string `json:"name"`
	Content  string `json:"content"`
	Revision int64  `json:"revision"`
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
	err = tx.QueryRowContext(ctx, `SELECT revision FROM memory WHERE space_id=? AND name=?`, spaceID, name).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	if current != targetRevision {
		return d, ErrStale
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
	err = tx.QueryRowContext(ctx, `SELECT revision FROM memory WHERE space_id=? AND name=?`, spaceID, d.Name).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if current != targetRevision {
		return ErrStale
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO memory(space_id,name,content,revision) VALUES(?,?,?,?) ON CONFLICT(space_id,name) DO UPDATE SET content=excluded.content,revision=excluded.revision`, spaceID, d.Name, d.Content, current+1); err != nil {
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

func appendUpdate(ctx context.Context, tx *sql.Tx, spaceID int64, kind string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE threads SET revision=revision+1 WHERE space_id=?`, spaceID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO updates(space_id,sequence,kind) SELECT ?,COALESCE(MAX(sequence),0)+1,? FROM updates WHERE space_id=?`, spaceID, kind, spaceID)
	return err
}

func (s *Store) ReadMemory(ctx context.Context, space, name string) (Memory, error) {
	var m Memory
	err := s.db.QueryRowContext(ctx, `SELECT memory.name,memory.content,memory.revision FROM memory JOIN spaces ON spaces.id=memory.space_id WHERE spaces.name=? AND memory.name=?`, space, name).Scan(&m.Name, &m.Content, &m.Revision)
	return m, err
}
