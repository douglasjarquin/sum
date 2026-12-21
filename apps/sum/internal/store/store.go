// Package store owns durable Thread records.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var ErrConflict = errors.New("request ID already used with different content")

// SchemaVersion is the newest durable SQLite layout this binary can open or migrate to.
const SchemaVersion = 13

type Store struct {
	db             *sql.DB
	connectionLock sync.Map
}

type Receipt struct {
	MessageID int64 `json:"message_id"`
	AttemptID int64 `json:"attempt_id"`
	Sequence  int64 `json:"sequence"`
}

type Message struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
}

type Snapshot struct {
	ThreadID          int64              `json:"thread_id"`
	ThreadRevision    int64              `json:"thread_revision"`
	Sequence          int64              `json:"sequence"`
	Messages          []Message          `json:"messages"`
	Decisions         []Decision         `json:"decisions"`
	Memory            []Memory           `json:"memory"`
	Attempts          []Attempt          `json:"attempts"`
	Connections       []Connection       `json:"connections"`
	ProviderQuestions []ProviderQuestion `json:"provider_questions"`
	Routines          []RoutineView      `json:"routines"`
	Board             *Board             `json:"board,omitempty"`
	Results           []Result           `json:"results"`
	ResultsTruncated  bool               `json:"results_truncated,omitempty"`
	Projects          []Project          `json:"projects"`
	SkillSources      []SkillSource      `json:"skill_sources"`
	Views             []View             `json:"views"`
}

func Open(path string) (*Store, error) {
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout%285000%29"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var userVersion int
	if err = db.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil {
		db.Close()
		return nil, err
	}
	if userVersion > SchemaVersion {
		db.Close()
		return nil, fmt.Errorf("unsupported database version %d: this sum binary supports at most schema version %d; upgrade sum before opening or restoring this database", userVersion, SchemaVersion)
	}
	if _, err = db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		db.Close()
		return nil, err
	}
	if userVersion != 0 {
		if err = validateSumSchemaOwnership(context.Background(), db, int64(userVersion)); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err = migrate(db, initialSchema); err != nil {
		db.Close()
		return nil, err
	}
	if _, err = db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

const initialSchema = `CREATE TABLE spaces (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE);
CREATE TABLE threads (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL UNIQUE REFERENCES spaces(id), revision INTEGER NOT NULL DEFAULT 1);
CREATE TABLE projects (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL REFERENCES spaces(id), name TEXT NOT NULL, root TEXT NOT NULL, revision INTEGER NOT NULL DEFAULT 1, UNIQUE(space_id,name));
CREATE TABLE project_requests (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, name TEXT NOT NULL, root TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY(space_id,request_id));
CREATE TABLE tool_receipts (id INTEGER PRIMARY KEY, attempt_id INTEGER NOT NULL REFERENCES attempts(id), call_id TEXT NOT NULL, name TEXT NOT NULL, fingerprint TEXT NOT NULL, outcome TEXT NOT NULL, revision INTEGER NOT NULL DEFAULT 1, UNIQUE(attempt_id,call_id));
CREATE TABLE messages (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL REFERENCES spaces(id), text TEXT NOT NULL);
CREATE TABLE attempts (id INTEGER PRIMARY KEY, message_id INTEGER NOT NULL REFERENCES messages(id), state TEXT NOT NULL, backend_ref TEXT NOT NULL DEFAULT '', outcome TEXT NOT NULL DEFAULT '');
CREATE TABLE assistant_chunks (attempt_id INTEGER NOT NULL REFERENCES attempts(id), ordinal INTEGER NOT NULL, text TEXT NOT NULL, PRIMARY KEY(attempt_id,ordinal));
CREATE TABLE continuations (parent_attempt_id INTEGER NOT NULL REFERENCES attempts(id), child_attempt_id INTEGER NOT NULL UNIQUE REFERENCES attempts(id));
CREATE TABLE continuation_requests (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, child_attempt_id INTEGER NOT NULL REFERENCES attempts(id), PRIMARY KEY(space_id,request_id));
CREATE TABLE cancellation_requests (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, state TEXT NOT NULL, PRIMARY KEY(space_id,request_id));
CREATE TABLE updates (space_id INTEGER NOT NULL REFERENCES spaces(id), sequence INTEGER NOT NULL, kind TEXT NOT NULL, message_id INTEGER REFERENCES messages(id), PRIMARY KEY(space_id, sequence));
CREATE TABLE request_keys (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, kind TEXT NOT NULL, fingerprint TEXT NOT NULL, PRIMARY KEY(space_id,request_id));
CREATE TABLE requests (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, fingerprint TEXT NOT NULL, message_id INTEGER NOT NULL REFERENCES messages(id), attempt_id INTEGER NOT NULL REFERENCES attempts(id), sequence INTEGER NOT NULL, PRIMARY KEY(space_id, request_id), FOREIGN KEY(space_id, sequence) REFERENCES updates(space_id, sequence));
CREATE TABLE memory (space_id INTEGER NOT NULL REFERENCES spaces(id), name TEXT NOT NULL, content TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY(space_id,name));
CREATE TABLE skill_sources (space_id INTEGER NOT NULL REFERENCES spaces(id), name TEXT NOT NULL, root TEXT NOT NULL, relative_path TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY(space_id,name));
CREATE TABLE skill_requests (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, name TEXT NOT NULL, root TEXT NOT NULL, relative_path TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY(space_id,request_id));
CREATE TABLE decisions (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL REFERENCES spaces(id), name TEXT NOT NULL, content TEXT NOT NULL, target_revision INTEGER NOT NULL, revision INTEGER NOT NULL, state TEXT NOT NULL);
CREATE TABLE decision_requests (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, fingerprint TEXT NOT NULL, decision_id INTEGER NOT NULL REFERENCES decisions(id), PRIMARY KEY(space_id,request_id));
CREATE TABLE results (id INTEGER PRIMARY KEY, space_id INTEGER NOT NULL REFERENCES spaces(id), kind TEXT NOT NULL, content TEXT NOT NULL, origin TEXT NOT NULL, artifact_host TEXT NOT NULL, artifact_path TEXT NOT NULL, revision INTEGER NOT NULL);
CREATE TABLE result_requests (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, result_id INTEGER NOT NULL REFERENCES results(id), PRIMARY KEY(space_id,request_id));
CREATE TABLE views (space_id INTEGER NOT NULL REFERENCES spaces(id), name TEXT NOT NULL, kind_filter TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY(space_id,name));
CREATE TABLE view_requests (space_id INTEGER NOT NULL REFERENCES spaces(id), request_id TEXT NOT NULL, name TEXT NOT NULL, kind_filter TEXT NOT NULL, revision INTEGER NOT NULL, PRIMARY KEY(space_id,request_id));
PRAGMA user_version=1;`

func migrate(db *sql.DB, schema string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		tx.Rollback()
		return err
	}
	if version > SchemaVersion {
		tx.Rollback()
		return fmt.Errorf("unsupported database version %d: this sum binary supports at most schema version %d; upgrade sum before opening or restoring this database", version, SchemaVersion)
	}
	if version == 0 {
		var existing int
		if err = tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name NOT GLOB 'sqlite_*'`).Scan(&existing); err != nil {
			tx.Rollback()
			return err
		}
		if existing != 0 {
			tx.Rollback()
			return errors.New("unrecognized nonempty database")
		}
		_, err = tx.Exec(schema)
		if err != nil {
			tx.Rollback()
			return err
		}
		version = 1
	}
	if version == 1 {
		if _, err = tx.Exec(workSchema); err != nil {
			tx.Rollback()
			return err
		}
		if _, err = tx.Exec(`PRAGMA user_version=2`); err != nil {
			tx.Rollback()
			return err
		}
		version = 2
	}
	if version == 2 {
		if _, err = tx.Exec(selectionSchema); err != nil {
			tx.Rollback()
			return err
		}
		version = 4
	}
	if version == 3 {
		if _, err = tx.Exec(selectionUpgrade); err != nil {
			tx.Rollback()
			return err
		}
		version = 4
	}
	if version == 4 {
		if _, err = tx.Exec(connectionsSchema); err != nil {
			tx.Rollback()
			return err
		}
		version = 5
	}
	if version == 5 {
		if err = migrateConnectionsV5ToV6(tx); err != nil {
			tx.Rollback()
			return err
		}
		if _, err = tx.Exec(`PRAGMA user_version=6`); err != nil {
			tx.Rollback()
			return err
		}
		version = 6
	}
	if version == 6 {
		if _, err = tx.Exec(routinesSchema); err != nil {
			tx.Rollback()
			return err
		}
		version = 7
	}
	if version == 7 {
		if _, err = tx.Exec(eventsSchema); err != nil {
			tx.Rollback()
			return err
		}
		version = 8
	}
	if version == 8 {
		if err = migrateDomainV8ToV9(context.Background(), tx); err != nil {
			tx.Rollback()
			return err
		}
		version = 9
	}
	if version == 9 {
		if err = migrateSettlementV9ToV10(tx); err != nil {
			tx.Rollback()
			return err
		}
		version = 10
	}
	if version == 10 {
		if err = migrateTaskProvenanceV10ToV11(tx); err != nil {
			tx.Rollback()
			return err
		}
		version = 11
	}
	if version == 11 {
		if err = migrateDelegationV11ToV12(tx); err != nil {
			tx.Rollback()
			return err
		}
		version = 12
	}
	if version == 12 {
		if err = migrateOAuthV12ToV13(tx); err != nil {
			tx.Rollback()
			return err
		}
		version = 13
	}
	if err = ensureIntentBinding(tx); err != nil {
		tx.Rollback()
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return nil
}

func (s *Store) Checkpoint() error {
	var busy, frames, checkpointed int
	if err := s.db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &checkpointed); err != nil {
		return err
	}
	if busy != 0 || frames != checkpointed {
		return errors.New("sqlite WAL checkpoint is incomplete")
	}
	return nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) LockConnection(connectionID string) func() {
	value, _ := s.connectionLock.LoadOrStore(connectionID, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// Send commits a request and its attempt intent atomically before returning its receipt.
func (s *Store) Send(ctx context.Context, space, requestID, text string) (Receipt, error) {
	var receipt Receipt
	if !validSpace(space) || requestID == "" || text == "" {
		return receipt, errors.New("space, request ID and text are required")
	}
	sum := sha256.Sum256([]byte(text))
	fingerprint := hex.EncodeToString(sum[:])
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return receipt, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "send", fingerprint); err != nil {
		return receipt, err
	}
	var existing string
	err = tx.QueryRowContext(ctx, `SELECT fingerprint,message_id,attempt_id,sequence FROM requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existing, &receipt.MessageID, &receipt.AttemptID, &receipt.Sequence)
	if err == nil {
		if existing != fingerprint {
			return Receipt{}, ErrConflict
		}
		return receipt, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO messages(space_id,text) VALUES(?,?)`, spaceID, text)
	if err != nil {
		return Receipt{}, err
	}
	if receipt.MessageID, err = result.LastInsertId(); err != nil {
		return Receipt{}, err
	}
	result, err = tx.ExecContext(ctx, `INSERT INTO attempts(message_id,state) VALUES(?,'pending')`, receipt.MessageID)
	if err != nil {
		return Receipt{}, err
	}
	if receipt.AttemptID, err = result.LastInsertId(); err != nil {
		return Receipt{}, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(sequence),0)+1 FROM updates WHERE space_id=?`, spaceID).Scan(&receipt.Sequence); err != nil {
		return Receipt{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO updates(space_id,sequence,kind,message_id) VALUES(?,?,'message',?)`, spaceID, receipt.Sequence, receipt.MessageID); err != nil {
		return Receipt{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE threads SET revision=revision+1 WHERE space_id=?`, spaceID); err != nil {
		return Receipt{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO requests(space_id,request_id,fingerprint,message_id,attempt_id,sequence) VALUES(?,?,?,?,?,?)`, spaceID, requestID, fingerprint, receipt.MessageID, receipt.AttemptID, receipt.Sequence); err != nil {
		return Receipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return Receipt{}, fmt.Errorf("commit send: %w", err)
	}
	return receipt, nil
}

func (s *Store) Snapshot(ctx context.Context, space string) (Snapshot, error) {
	return s.snapshotAt(ctx, space, nil, time.Now().UnixMilli())
}

func (s *Store) SnapshotAt(ctx context.Context, space string, now int64) (Snapshot, error) {
	return s.snapshotAt(ctx, space, nil, now)
}

// The watermark and rows must describe one committed view, even across a concurrent write.
func (s *Store) snapshot(ctx context.Context, space string, afterWatermark func()) (Snapshot, error) {
	return s.snapshotAt(ctx, space, afterWatermark, time.Now().UnixMilli())
}

func (s *Store) snapshotAt(ctx context.Context, space string, afterWatermark func(), now int64) (Snapshot, error) {
	snapshot := Snapshot{Messages: []Message{}, Decisions: []Decision{}, Memory: []Memory{}, Attempts: []Attempt{}, Connections: []Connection{}, ProviderQuestions: []ProviderQuestion{}, Routines: []RoutineView{}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return snapshot, err
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT threads.id FROM threads JOIN spaces ON spaces.id=threads.space_id WHERE spaces.name=?),0),COALESCE((SELECT threads.revision FROM threads JOIN spaces ON spaces.id=threads.space_id WHERE spaces.name=?),0)`, space, space).Scan(&snapshot.ThreadID, &snapshot.ThreadRevision); err != nil {
		return snapshot, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(updates.sequence),0) FROM updates JOIN spaces ON spaces.id=updates.space_id WHERE spaces.name=?`, space).Scan(&snapshot.Sequence); err != nil {
		return snapshot, err
	}
	if afterWatermark != nil {
		afterWatermark()
	}
	rows, err := tx.QueryContext(ctx, `SELECT messages.id,messages.text FROM messages JOIN spaces ON spaces.id=messages.space_id WHERE spaces.name=? ORDER BY messages.id`, space)
	if err != nil {
		return snapshot, err
	}
	for rows.Next() {
		var m Message
		if err = rows.Scan(&m.ID, &m.Text); err != nil {
			rows.Close()
			return snapshot, err
		}
		snapshot.Messages = append(snapshot.Messages, m)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return snapshot, err
	}
	if err = rows.Close(); err != nil {
		return snapshot, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT decisions.id,decisions.revision,decisions.target_revision,decisions.name,decisions.content,decisions.state FROM decisions JOIN spaces ON spaces.id=decisions.space_id WHERE spaces.name=? AND decisions.state='pending' ORDER BY decisions.id`, space)
	if err != nil {
		return snapshot, err
	}
	for rows.Next() {
		var d Decision
		if err = rows.Scan(&d.ID, &d.Revision, &d.TargetRevision, &d.Name, &d.Content, &d.State); err != nil {
			rows.Close()
			return snapshot, err
		}
		snapshot.Decisions = append(snapshot.Decisions, d)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return snapshot, err
	}
	if err = rows.Close(); err != nil {
		return snapshot, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT `+memoryColumns+` FROM memory JOIN spaces ON spaces.id=memory.space_id WHERE spaces.name=? AND (memory.scope='space' OR EXISTS (SELECT 1 FROM projects WHERE projects.space_id=memory.space_id AND projects.root=memory.project_root)) ORDER BY memory.name,memory.scope,memory.project_root`, space)
	if err != nil {
		return snapshot, err
	}
	for rows.Next() {
		m, scanErr := scanMemory(rows)
		if scanErr != nil {
			rows.Close()
			return snapshot, scanErr
		}
		snapshot.Memory = append(snapshot.Memory, m)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return snapshot, err
	}
	if err = rows.Close(); err != nil {
		return snapshot, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT attempts.id,attempts.message_id,COALESCE(continuations.parent_attempt_id,0),attempts.state,attempts.backend_ref,attempts.outcome,COALESCE((SELECT group_concat(text,'') FROM (SELECT text FROM assistant_chunks WHERE attempt_id=attempts.id ORDER BY ordinal)),'') FROM attempts JOIN messages ON messages.id=attempts.message_id JOIN spaces ON spaces.id=messages.space_id LEFT JOIN continuations ON continuations.child_attempt_id=attempts.id WHERE spaces.name=? ORDER BY attempts.id`, space)
	if err != nil {
		return snapshot, err
	}
	for rows.Next() {
		var a Attempt
		if err = rows.Scan(&a.ID, &a.MessageID, &a.ParentAttemptID, &a.State, &a.BackendRef, &a.Outcome, &a.Text); err != nil {
			rows.Close()
			return snapshot, err
		}
		snapshot.Attempts = append(snapshot.Attempts, a)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return snapshot, err
	}
	if err = rows.Close(); err != nil {
		return snapshot, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT `+connectionColumns+` FROM connections ORDER BY created_at,connection_id`)
	if err != nil {
		return snapshot, err
	}
	for rows.Next() {
		connection, scanErr := scanConnection(rows)
		if scanErr != nil {
			rows.Close()
			return snapshot, scanErr
		}
		snapshot.Connections = append(snapshot.Connections, connection)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return snapshot, err
	}
	if err = rows.Close(); err != nil {
		return snapshot, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT `+questionColumns+` FROM provider_questions ORDER BY created_at,question_id`)
	if err != nil {
		return snapshot, err
	}
	for rows.Next() {
		question, scanErr := scanQuestion(rows)
		if scanErr != nil {
			rows.Close()
			return snapshot, scanErr
		}
		snapshot.ProviderQuestions = append(snapshot.ProviderQuestions, question)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return snapshot, err
	}
	if err = rows.Close(); err != nil {
		return snapshot, err
	}
	snapshot.Routines, err = routineViewsTx(ctx, tx, space, false)
	if err != nil {
		return snapshot, err
	}
	if err = snapshotDomainTx(ctx, tx, &snapshot, space, now); err != nil {
		return snapshot, err
	}
	return snapshot, tx.Commit()
}
