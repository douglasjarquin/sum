package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	ErrBlocked          = errors.New("task is blocked by an open dependency")
	ErrHeld             = errors.New("task is held")
	ErrAlreadyQueued    = errors.New("task is already queued")
	ErrNotStartable     = errors.New("task cannot start")
	ErrNotParkable      = errors.New("task cannot be parked")
	ErrNotParked        = errors.New("task is not parked")
	ErrUnresolvedLaunch = errors.New("unresolved launch must be reconciled before replacement")
	ErrWriterClaimed    = errors.New("task already has a writer")
	ErrCloseEvidence    = errors.New("close requires finish evidence and authority")
	ErrNotActive        = errors.New("task is not active")
	ErrLaunchRefused    = errors.New("launch refused")
)

type WorkTask struct {
	ID               int64          `json:"id"`
	Title            string         `json:"title"`
	Lifecycle        string         `json:"lifecycle"`
	Activity         string         `json:"activity"`
	StartPolicy      string         `json:"start_policy"`
	Parked           bool           `json:"parked"`
	BacklogSince     int64          `json:"backlog_since,omitempty"`
	StartedAt        int64          `json:"started_at,omitempty"`
	ClosedAt         int64          `json:"closed_at,omitempty"`
	ClosureAuthority string         `json:"closure_authority,omitempty"`
	ClosureEvidence  string         `json:"closure_evidence,omitempty"`
	FactoryRepo      string         `json:"factory_repo,omitempty"`
	FactoryIssue     int64          `json:"factory_issue,omitempty"`
	ReadyDecision    bool           `json:"ready_decision"`
	Held             bool           `json:"held"`
	Blocked          bool           `json:"blocked"`
	Group            string         `json:"group"`
	Writer           *WorkWriter    `json:"writer,omitempty"`
	Intents          []WorkIntent   `json:"intents"`
	Reports          []WorkReport   `json:"reports"`
	Decisions        []WorkDecision `json:"decisions"`
	WaitsOn          []WorkBlocker  `json:"waits_on"`
	Holds            []WorkHold     `json:"holds"`
	Selection        *Selection     `json:"selection,omitempty"`
	Revision         int64          `json:"revision"`
}

type WorkWriter struct {
	IntentID int64  `json:"intent_id"`
	Address  string `json:"address"`
	Claimed  bool   `json:"claimed"`
}

type WorkIntent struct {
	ID                     int64           `json:"id"`
	Ordinal                int64           `json:"ordinal"`
	Profile                string          `json:"profile"`
	Harness                string          `json:"harness"`
	Argv                   []string        `json:"argv"`
	Parentage              string          `json:"parentage"`
	Parent                 string          `json:"parent_address,omitempty"`
	Cwd                    string          `json:"cwd"`
	State                  string          `json:"state"`
	Address                string          `json:"hc_address,omitempty"`
	Host                   string          `json:"hc_host,omitempty"`
	OriginalHost           string          `json:"original_host,omitempty"`
	OriginalAccount        string          `json:"original_account,omitempty"`
	OriginalCoreID         string          `json:"original_core_id,omitempty"`
	OriginalCoreGeneration int             `json:"original_core_generation,omitempty"`
	Workspace              string          `json:"workspace,omitempty"`
	Conversation           string          `json:"conversation,omitempty"`
	Model                  string          `json:"model,omitempty"`
	Account                string          `json:"account,omitempty"`
	Outcome                string          `json:"outcome,omitempty"`
	FirstSent              bool            `json:"first_sent,omitempty"`
	Name                   string          `json:"name"`
	ReservationID          string          `json:"reservation_id,omitempty"`
	Limits                 json.RawMessage `json:"limits,omitempty"`
	CommandDigest          string          `json:"-"`
}

type WorkReport struct {
	ID           int64  `json:"id"`
	IntentID     int64  `json:"intent_id"`
	Kind         string `json:"kind"`
	Content      string `json:"content"`
	ArtifactHost string `json:"artifact_host,omitempty"`
	ArtifactPath string `json:"artifact_path,omitempty"`
}

type WorkDecision struct {
	ID       int64  `json:"id"`
	Prompt   string `json:"prompt"`
	Revision int64  `json:"revision"`
	State    string `json:"state"`
	Answer   string `json:"answer,omitempty"`
}

type WorkBlocker struct {
	TaskID    int64  `json:"task_id"`
	Title     string `json:"title"`
	Lifecycle string `json:"lifecycle"`
}

type WorkHold struct {
	ID     int64  `json:"id"`
	Reason string `json:"reason"`
}

type Board struct {
	Waiting []WorkTask `json:"waiting"`
	Backlog []WorkTask `json:"backlog"`
	Queued  []WorkTask `json:"queued"`
	Working []WorkTask `json:"working"`
	Done    []WorkTask `json:"done"`
	History []WorkTask `json:"history"`
}

type LaunchSpec struct {
	Profile                string
	Harness                string
	Argv                   []string
	Parentage              string
	ParentAddress          string
	Cwd                    string
	OriginalHost           string
	OriginalAccount        string
	OriginalCoreID         string
	OriginalCoreGeneration int
	ReservationID          string
	Limits                 json.RawMessage
	CommandIdentity        string
	TemplateVerified       bool
	VerifiedHarness        string
	VerifiedCommand        string
}

func (s *Store) CreateTask(ctx context.Context, space, requestID, title, policy string, now int64) (WorkTask, error) {
	var task WorkTask
	if !validSpace(space) || requestID == "" || title == "" || (policy != "when-ready" && policy != "on-request") {
		return task, errors.New("space, request ID, title and start policy are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return task, err
	}
	defer tx.Rollback()
	spaceID, err := ensureSpace(ctx, tx, space)
	if err != nil {
		return task, err
	}
	if err = claimRequest(ctx, tx, spaceID, requestID, "create-task", policy+"\n"+title); err != nil {
		return task, err
	}
	var existing int64
	err = tx.QueryRowContext(ctx, `SELECT task_id FROM work_requests WHERE space_id=? AND request_id=?`, spaceID, requestID).Scan(&existing)
	if err == nil {
		if err = tx.Commit(); err != nil {
			return task, err
		}
		return s.InspectTask(ctx, space, existing, now)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return task, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO work_tasks(space_id,title,lifecycle,activity,start_policy) VALUES(?,?,'open','',?)`, spaceID, title, policy)
	if err != nil {
		return task, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return task, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO work_requests(space_id,request_id,task_id) VALUES(?,?,?)`, spaceID, requestID, id); err != nil {
		return task, err
	}
	if err = noteBoard(ctx, tx, id); err != nil {
		return task, err
	}
	if err = tx.Commit(); err != nil {
		return task, err
	}
	return s.InspectTask(ctx, space, id, now)
}

func (s *Store) QueueTask(ctx context.Context, space string, id, now int64) (WorkTask, error) {
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "open" || task.StartedAt != 0 {
			return ErrNotStartable
		}
		if task.StartPolicy == "when-ready" {
			return ErrAlreadyQueued
		}
		task.StartPolicy = "when-ready"
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET start_policy='when-ready', revision=revision+1 WHERE id=?`, id)
		return err
	})
}

func (s *Store) StartTask(ctx context.Context, space string, id, now int64) (WorkTask, error) {
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle == "done" || task.Lifecycle == "dropped" {
			return ErrNotStartable
		}
		blocked, held, err := blocks(ctx, tx, id)
		if err != nil {
			return err
		}
		if blocked {
			return ErrBlocked
		}
		if held {
			return ErrHeld
		}
		if task.Lifecycle == "active" && task.BacklogSince == 0 {
			return ErrNotStartable
		}
		if task.Lifecycle == "open" {
			_, err = tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='active', activity='starting', started_at=?, revision=revision+1 WHERE id=?`, now, id)
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE work_tasks SET backlog_since=NULL, activity='starting', revision=revision+1 WHERE id=?`, id)
		return err
	})
}

func (s *Store) ParkTask(ctx context.Context, space string, id, now int64) (WorkTask, error) {
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "active" || task.BacklogSince != 0 {
			return ErrNotParkable
		}
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET backlog_since=?, activity='idle', revision=revision+1 WHERE id=?`, now, id)
		return err
	})
}

func (s *Store) ResumeTask(ctx context.Context, space string, id, now int64) (WorkTask, error) {
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "active" || task.BacklogSince == 0 {
			return ErrNotParked
		}
		blocked, held, err := blocks(ctx, tx, id)
		if err != nil {
			return err
		}
		if blocked {
			return ErrBlocked
		}
		if held {
			return ErrHeld
		}
		activity := "starting"
		var claimed int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1`, id).Scan(&claimed)
		if err != nil {
			return err
		}
		if claimed == 1 {
			activity = "running"
		}
		_, err = tx.ExecContext(ctx, `UPDATE work_tasks SET backlog_since=NULL, activity=?, revision=revision+1 WHERE id=?`, activity, id)
		return err
	})
}

func (s *Store) CloseTask(ctx context.Context, space string, id, now int64, evidence, authority string) (WorkTask, error) {
	if evidence == "" || authority == "" {
		return WorkTask{}, ErrCloseEvidence
	}
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle == "done" {
			if task.ClosureEvidence == evidence && task.ClosureAuthority == authority {
				return nil
			}
			return ErrConflict
		}
		if task.Lifecycle != "active" && task.Lifecycle != "open" {
			return ErrNotStartable
		}
		if err := refuseOpenReservation(ctx, tx, id); err != nil {
			return err
		}
		var claimed int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1`, id).Scan(&claimed); err != nil {
			return err
		}
		if claimed != 0 {
			return ErrWriterClaimed
		}
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='done', activity='', closed_at=?, closure_evidence=?, closure_authority=?, backlog_since=NULL, revision=revision+1 WHERE id=?`, now, evidence, authority, id)
		return err
	})
}

func (s *Store) DropTask(ctx context.Context, space string, id, now int64) (WorkTask, error) {
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "open" && task.Lifecycle != "active" {
			return ErrNotStartable
		}
		if err := refuseOpenReservation(ctx, tx, id); err != nil {
			return err
		}
		var claimed int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1`, id).Scan(&claimed); err != nil {
			return err
		}
		if claimed != 0 {
			return ErrWriterClaimed
		}
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='dropped', activity='', closed_at=?, backlog_since=NULL, revision=revision+1 WHERE id=?`, now, id)
		return err
	})
}

func (s *Store) AddDependency(ctx context.Context, space string, id, waitsOn, now int64) (WorkTask, error) {
	if id == waitsOn {
		return WorkTask{}, errors.New("a task cannot depend on itself")
	}
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		var other int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_tasks WHERE id=? AND space_id=(SELECT space_id FROM work_tasks WHERE id=?)`, waitsOn, id).Scan(&other)
		if err != nil {
			return err
		}
		if other != 1 {
			return errors.New("dependency is not in this space")
		}
		var cycle int
		err = tx.QueryRowContext(ctx, `WITH RECURSIVE chain(id) AS (SELECT ? UNION SELECT waits_on FROM work_dependencies JOIN chain ON work_dependencies.task_id=chain.id) SELECT COUNT(*) FROM chain WHERE id=?`, waitsOn, id).Scan(&cycle)
		if err != nil {
			return err
		}
		if cycle != 0 {
			return errors.New("dependency would cycle")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO work_dependencies(task_id,waits_on) VALUES(?,?) ON CONFLICT DO NOTHING`, id, waitsOn)
		return err
	})
}

func (s *Store) AddHold(ctx context.Context, space string, id, now int64, reason string) (WorkTask, error) {
	if reason == "" {
		return WorkTask{}, errors.New("hold reason is required")
	}
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO work_holds(task_id,reason) VALUES(?,?)`, id, reason)
		return err
	})
}

func (s *Store) ReleaseHold(ctx context.Context, space string, id, holdID, now int64) (WorkTask, error) {
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		result, err := tx.ExecContext(ctx, `UPDATE work_holds SET released_at=? WHERE id=? AND task_id=? AND released_at IS NULL`, now, holdID, id)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("hold is not open")
		}
		return nil
	})
}

func (s *Store) OpenDecision(ctx context.Context, space string, id, now int64, prompt string) (WorkTask, error) {
	if prompt == "" {
		return WorkTask{}, errors.New("decision prompt is required")
	}
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO work_decisions(task_id,prompt,revision,state) VALUES(?,?,1,'ready')`, id, prompt)
		return err
	})
}

func (s *Store) SettleDecision(ctx context.Context, space string, id, decisionID, revision, now int64, answer string) (WorkTask, error) {
	if answer == "" {
		return WorkTask{}, errors.New("decision answer is required")
	}
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		result, err := tx.ExecContext(ctx, `UPDATE work_decisions SET state='settled', answer=?, revision=revision+1 WHERE id=? AND task_id=? AND revision=? AND state='ready'`, answer, decisionID, id, revision)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return errors.New("decision is stale")
		}
		return nil
	})
}

func (s *Store) LinkFactory(ctx context.Context, space string, id, now int64, repo string, issue int64) (WorkTask, error) {
	if repo == "" || issue <= 0 || strings.Contains(repo, " ") {
		return WorkTask{}, errors.New("factory link requires a repository and issue")
	}
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET factory_repo=?, factory_issue=?, revision=revision+1 WHERE id=?`, repo, issue, id)
		return err
	})
}

func (s *Store) InterruptTask(ctx context.Context, space string, id, now int64) (WorkTask, error) {
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "active" {
			return ErrNotActive
		}
		_, err := tx.ExecContext(ctx, `UPDATE work_tasks SET activity='interrupted', revision=revision+1 WHERE id=?`, id)
		return err
	})
}

func (s *Store) RecordTurn(ctx context.Context, space string, id, intentID, now int64, requestID, kind, content, artifactHost, artifactPath string) (WorkTask, error) {
	if kind == "" || content == "" {
		return WorkTask{}, errors.New("turn report requires a kind and content")
	}
	if (artifactHost == "") != (artifactPath == "") || len(artifactHost) > 256 || len(artifactPath) > 4096 {
		return WorkTask{}, errors.New("artifact host and path must be paired and within size limits")
	}
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "active" {
			return ErrNotActive
		}
		if requestID != "" {
			var existing int
			err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_reports WHERE task_id=? AND request_id=?`, id, requestID).Scan(&existing)
			if err != nil {
				return err
			}
			if existing != 0 {
				return nil
			}
		}
		var owner int64
		err := tx.QueryRowContext(ctx, `SELECT task_id FROM work_intents WHERE id=?`, intentID).Scan(&owner)
		if err != nil {
			return err
		}
		if owner != id {
			return errors.New("report intent belongs to another task")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO work_reports(task_id,intent_id,request_id,kind,content,artifact_host,artifact_path) VALUES(?,?,?,?,?,?,?)`, id, intentID, requestID, kind, content, artifactHost, artifactPath); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE work_tasks SET activity='idle', revision=revision+1 WHERE id=? AND activity IN ('starting','running')`, id)
		return err
	})
}

func (s *Store) BeginLaunch(ctx context.Context, space string, id int64, spec LaunchSpec) (WorkIntent, error) {
	var intent WorkIntent
	if err := validateLaunch(spec); err != nil {
		return intent, err
	}
	encoded, err := json.Marshal([]string{})
	if err != nil {
		return intent, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return intent, err
	}
	defer tx.Rollback()
	task, err := lockTask(ctx, tx, space, id)
	if err != nil {
		return intent, err
	}
	if task.Lifecycle != "active" || task.BacklogSince != 0 {
		return intent, ErrLaunchRefused
	}
	blocked, held, err := blocks(ctx, tx, id)
	if err != nil {
		return intent, err
	}
	if blocked || held {
		return intent, ErrLaunchRefused
	}
	var claimed, unresolved int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1`, id).Scan(&claimed); err != nil {
		return intent, err
	}
	if claimed != 0 {
		return intent, ErrWriterClaimed
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_intents WHERE task_id=? AND (state IN ('dispatching','ambiguous') OR id IN (SELECT intent_id FROM work_writers WHERE task_id=? AND claimed=1))`, id, id).Scan(&unresolved); err != nil {
		return intent, err
	}
	if unresolved != 0 {
		return intent, ErrUnresolvedLaunch
	}
	var ordinal int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(ordinal),0)+1 FROM work_intents WHERE task_id=?`, id).Scan(&ordinal); err != nil {
		return intent, err
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return intent, err
	}
	name := "sum-" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(nonce[:]))
	limits := spec.Limits
	if len(limits) == 0 {
		limits = []byte("{}")
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO work_intents(task_id,ordinal,profile,harness,argv_json,parentage,parent_address,cwd,state,outcome,name,reservation_id,limits_json,command_digest,original_host,original_account,original_core_id,original_core_generation) VALUES(?,?,?,?,?,?,?,?,'dispatching','opened',?,?,?,?,?,?,?,?)`, id, ordinal, spec.Profile, spec.Harness, string(encoded), spec.Parentage, spec.ParentAddress, spec.Cwd, name, spec.ReservationID, string(limits), spec.CommandIdentity, spec.OriginalHost, spec.OriginalAccount, spec.OriginalCoreID, spec.OriginalCoreGeneration)
	if err != nil {
		return intent, err
	}
	intentID, err := result.LastInsertId()
	if err != nil {
		return intent, err
	}
	if err = noteBoard(ctx, tx, id); err != nil {
		return intent, err
	}
	if err = tx.Commit(); err != nil {
		return intent, err
	}
	intent = WorkIntent{ID: intentID, Ordinal: ordinal, Profile: spec.Profile, Harness: spec.Harness, Argv: spec.Argv, Parentage: spec.Parentage, Parent: spec.ParentAddress, Cwd: spec.Cwd, OriginalHost: spec.OriginalHost, OriginalAccount: spec.OriginalAccount, OriginalCoreID: spec.OriginalCoreID, OriginalCoreGeneration: spec.OriginalCoreGeneration, State: "dispatching", Outcome: "opened", Name: name, ReservationID: spec.ReservationID, Limits: limits, CommandDigest: spec.CommandIdentity}
	return intent, nil
}

type LaunchRecord struct {
	Kind         string
	Address      string
	Host         string
	Workspace    string
	Conversation string
	Model        string
	Account      string
	FirstSent    bool
	// Pending records a started attempt without exposing a writer.
	// PublishWriter makes it visible only after the shared claim agrees.
	Pending bool
}

func CommandDigest(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	sum := sha256.Sum256(frameArgv(argv))
	return hex.EncodeToString(sum[:])
}

func CommandDigestMatches(stored string, argv []string) bool {
	digest := CommandDigest(argv)
	return stored != "" && digest != "" && stored == digest
}

func frameArgv(argv []string) []byte {
	framed := binary.BigEndian.AppendUint32(nil, uint32(len(argv)))
	for _, arg := range argv {
		framed = binary.BigEndian.AppendUint32(framed, uint32(len(arg)))
		framed = append(framed, arg...)
	}
	return framed
}

func (s *Store) SettleUnstarted(ctx context.Context, intentID int64) error {
	return s.settlePhase(ctx, intentID, "claimed")
}

func (s *Store) SettleHoldingMiss(ctx context.Context, intentID int64) error {
	return s.settlePhase(ctx, intentID, "holding")
}

func (s *Store) SettleOpened(ctx context.Context, intentID int64) error {
	return s.settlePhase(ctx, intentID, "opened")
}

func (s *Store) NoteHCTerminal(ctx context.Context, intentID int64, address string, rejected bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state, outcome, current, reservationID string
	err = tx.QueryRowContext(ctx, `SELECT state,outcome,hc_address,reservation_id FROM work_intents WHERE id=?`, intentID).Scan(&state, &outcome, &current, &reservationID)
	if err != nil {
		return err
	}
	if reservationID == "" {
		return ErrUnresolvedLaunch
	}
	if (state == "reconciled_lost" && outcome == "finished") || (state == "rejected" && outcome == "rejected") {
		return tx.Commit()
	}
	if state != "started" && state != "ambiguous" && state != "dispatching" {
		return ErrUnresolvedLaunch
	}
	next := "hc-terminal"
	if rejected || outcome == "rejected" || outcome == "hc-terminal-rejected" {
		next = "hc-terminal-rejected"
	}
	if address == "" {
		address = current
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET outcome=?, hc_address=? WHERE id=? AND state IN ('started','ambiguous','dispatching')`, next, address, intentID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) NoteTerminalConflict(ctx context.Context, space string, taskID, selectionID int64, reservationID string, intentID int64) error {
	return s.noteAttemptFlag(ctx, space, taskID, selectionID, reservationID, "terminal_conflict", strconv.FormatInt(intentID, 10))
}

func (s *Store) ClearTerminalConflict(ctx context.Context, space string, taskID, selectionID int64, reservationID string) error {
	return s.clearAttemptFlag(ctx, space, taskID, selectionID, reservationID, "terminal_conflict")
}

func (s *Store) FinishReconciledLost(ctx context.Context, intentID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID int64
	var state, outcome, reservationID string
	err = tx.QueryRowContext(ctx, `SELECT task_id,state,outcome,reservation_id FROM work_intents WHERE id=?`, intentID).Scan(&taskID, &state, &outcome, &reservationID)
	if err != nil {
		return err
	}
	if reservationID == "" {
		return ErrUnresolvedLaunch
	}
	if state == "reconciled_lost" && outcome == "finished" {
		return tx.Commit()
	}
	if outcome == "rejected" || outcome == "hc-terminal-rejected" {
		return ErrUnresolvedLaunch
	}
	if state != "started" && state != "ambiguous" && state != "dispatching" {
		return ErrUnresolvedLaunch
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='reconciled_lost', outcome='finished' WHERE id=? AND reservation_id=?`, intentID, reservationID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_writers SET claimed=0 WHERE task_id=? AND intent_id=?`, taskID, intentID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) settlePhase(ctx context.Context, intentID int64, phase string) error {
	if phase != "claimed" && phase != "holding" && phase != "opened" {
		return ErrUnresolvedLaunch
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE work_intents SET state='nonstart', outcome='nonstart' WHERE id=? AND state='dispatching' AND outcome=? AND hc_address=''`, intentID, phase)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrUnresolvedLaunch
	}
	return tx.Commit()
}

func (s *Store) MarkLaunchBoundary(ctx context.Context, intentID int64, boundary string) error {
	if boundary != "holding" && boundary != "claimed" && boundary != "dispatched" {
		return ErrUnresolvedLaunch
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var state, outcome string
	if err = tx.QueryRowContext(ctx, `SELECT state,outcome FROM work_intents WHERE id=?`, intentID).Scan(&state, &outcome); err != nil {
		return err
	}
	if state != "dispatching" {
		return ErrUnresolvedLaunch
	}
	allowed := (outcome == "" || outcome == "opened") && (boundary == "holding" || boundary == "claimed" || boundary == "dispatched") || outcome == "holding" && boundary == "claimed" || outcome == "claimed" && boundary == "dispatched"
	if !allowed {
		return ErrUnresolvedLaunch
	}
	result, err := tx.ExecContext(ctx, `UPDATE work_intents SET outcome=? WHERE id=? AND state='dispatching' AND outcome=?`, boundary, intentID, outcome)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrUnresolvedLaunch
	}
	return tx.Commit()
}

func (s *Store) RecordLaunch(ctx context.Context, intentID int64, record LaunchRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID int64
	var state, reservationID string
	err = tx.QueryRowContext(ctx, `SELECT task_id,state,reservation_id FROM work_intents WHERE id=?`, intentID).Scan(&taskID, &state, &reservationID)
	if err != nil {
		return err
	}
	if state != "dispatching" {
		return ErrUnresolvedLaunch
	}
	switch record.Kind {
	case "started":
		if record.Address == "" {
			return errors.New("started launch requires an address")
		}
		var otherClaimed int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1 AND intent_id!=?`, taskID, intentID).Scan(&otherClaimed); err != nil {
			return err
		}
		if otherClaimed > 0 {
			return errors.New("launch refused: settle the claimed writer first")
		}
		if reservationID != "" {
			var held string
			err = tx.QueryRowContext(ctx, `SELECT reservation_state FROM work_selections WHERE task_id=? AND reservation_id=?`, taskID, reservationID).Scan(&held)
			if err != nil || held != "active" {
				return errors.New("launch refused: the shared receipt is not holding")
			}
		}
		firstSent := 0
		if record.FirstSent {
			firstSent = 1
		}
		outcome := "started"
		if record.Pending {
			outcome = "pending"
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='started', hc_address=?, hc_host=?, workspace=?, conversation=?, model=?, account=?, first_sent=?, outcome=? WHERE id=?`, record.Address, record.Host, record.Workspace, record.Conversation, record.Model, record.Account, firstSent, outcome, intentID); err != nil {
			return err
		}
		claimed := 1
		if record.Pending {
			claimed = 0
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO work_writers(task_id,intent_id,address,claimed) VALUES(?,?,?,?) ON CONFLICT(task_id) DO UPDATE SET intent_id=excluded.intent_id, address=excluded.address, claimed=excluded.claimed`, taskID, intentID, record.Address, claimed); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_tasks SET activity='running', revision=revision+1 WHERE id=? AND lifecycle='active'`, taskID); err != nil {
			return err
		}
		if err = noteBoard(ctx, tx, taskID); err != nil {
			return err
		}
	case "nonstart":
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='nonstart', outcome='nonstart' WHERE id=?`, intentID); err != nil {
			return err
		}
	case "rejected":
		if record.Address == "" {
			return errors.New("rejected launch requires an address")
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='rejected', hc_address=? WHERE id=?`, record.Address, intentID); err != nil {
			return err
		}
	default:
		if record.Address != "" {
			if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='ambiguous', hc_address=? WHERE id=?`, record.Address, intentID); err != nil {
				return err
			}
		} else if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='ambiguous' WHERE id=?`, intentID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) PublishWriter(ctx context.Context, intentID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID int64
	var state, reservationID, outcome string
	err = tx.QueryRowContext(ctx, `SELECT task_id,state,reservation_id,outcome FROM work_intents WHERE id=?`, intentID).Scan(&taskID, &state, &reservationID, &outcome)
	if err != nil {
		return err
	}
	if state != "started" || (outcome != "pending" && outcome != "pending-live") {
		return ErrUnresolvedLaunch
	}
	if reservationID != "" {
		var held string
		err = tx.QueryRowContext(ctx, `SELECT reservation_state FROM work_selections WHERE task_id=? AND reservation_id=?`, taskID, reservationID).Scan(&held)
		if err != nil || held != "active" {
			return errors.New("launch refused: the shared receipt is not holding")
		}
	}
	var otherClaimed int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1 AND intent_id!=?`, taskID, intentID).Scan(&otherClaimed); err != nil {
		return err
	}
	if otherClaimed > 0 {
		return errors.New("launch refused: settle the claimed writer first")
	}
	result, err := tx.ExecContext(ctx, `UPDATE work_writers SET claimed=1 WHERE task_id=? AND intent_id=? AND claimed=0`, taskID, intentID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrUnresolvedLaunch
	}
	result, err = tx.ExecContext(ctx, `UPDATE work_intents SET outcome='started' WHERE id=? AND outcome IN ('pending','pending-live')`, intentID)
	if err != nil {
		return err
	}
	n, err = result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrUnresolvedLaunch
	}
	if err = noteBoard(ctx, tx, taskID); err != nil {
		return err
	}
	return tx.Commit()
}

type WriterOwnership struct {
	TaskID         int64
	State          string
	Outcome        string
	Address        string
	WriterPresent  bool
	WriterIntentID int64
	WriterAddress  string
	WriterClaimed  bool
}

func (s *Store) WriterOwnership(ctx context.Context, intentID int64) (WriterOwnership, error) {
	var ownership WriterOwnership
	var writerIntent sql.NullInt64
	var writerAddress sql.NullString
	var writerClaimed sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT i.task_id,i.state,i.outcome,i.hc_address,w.intent_id,w.address,w.claimed FROM work_intents i LEFT JOIN work_writers w ON w.task_id=i.task_id WHERE i.id=?`, intentID).Scan(&ownership.TaskID, &ownership.State, &ownership.Outcome, &ownership.Address, &writerIntent, &writerAddress, &writerClaimed)
	if err != nil {
		return ownership, err
	}
	ownership.WriterPresent = writerIntent.Valid
	ownership.WriterIntentID = writerIntent.Int64
	ownership.WriterAddress = writerAddress.String
	ownership.WriterClaimed = writerClaimed.Valid && writerClaimed.Int64 != 0
	return ownership, nil
}

type ListedTerminal struct {
	Address        string
	Name           string
	Host           string
	CoreID         string
	CoreGeneration int
	Live           bool
	Terminal       bool
	TaskID         int64
	Attempt        int64
}

func TerminalLeadConsistent(lead, observed ListedTerminal) bool {
	return lead.Address == observed.Address && (lead.Name == "" || lead.Name == observed.Name) &&
		(lead.Host == "" || lead.Host == observed.Host) && (lead.TaskID == 0 || lead.TaskID == observed.TaskID) &&
		(lead.Attempt == 0 || lead.Attempt == observed.Attempt)
}

// TerminalIdentityMatches requires identity and status from the same terminal observation.
func TerminalIdentityMatches(intent WorkIntent, taskID int64, observed ListedTerminal) bool {
	return qualifiedLaunchName(intent.Name) && intent.OriginalHost != "" && intent.OriginalCoreID != "" && intent.OriginalCoreGeneration == 1 &&
		observed.CoreID == intent.OriginalCoreID && observed.CoreGeneration == intent.OriginalCoreGeneration && taskID > 0 && intent.Ordinal > 0 &&
		observed.Address != "" && (intent.Address == "" || observed.Address == intent.Address) &&
		observed.Name == intent.Name && (observed.Host == "" || observed.Host == intent.OriginalHost) &&
		observed.TaskID == taskID && observed.Attempt == intent.Ordinal
}

func LegacyLaunchIdentity(intent WorkIntent, taskID int64) bool {
	return taskID > 0 && intent.Ordinal > 0 && intent.Name == "w"+strconv.FormatInt(taskID, 10)+"-"+strconv.FormatInt(intent.Ordinal, 10)
}

func qualifiedLaunchName(name string) bool {
	if !strings.HasPrefix(name, "sum-") || len(name) != 30 {
		return false
	}
	decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(name[4:]))
	return err == nil && len(decoded) == 16
}

func UncontradictedTerminalAddress(name string, taskID, ordinal int64, found []ListedTerminal) (string, bool) {
	var address string
	matched := 0
	for _, item := range found {
		if item.Name != name || item.TaskID != taskID || item.Attempt != ordinal {
			continue
		}
		if item.Live || !item.Terminal || item.Address == "" {
			return "", false
		}
		if address == "" {
			address = item.Address
		} else if address != item.Address {
			return "", false
		}
		matched++
	}
	if matched != 1 {
		return "", false
	}
	for _, item := range found {
		if item.Address == address && (item.Live || !item.Terminal) {
			return "", false
		}
	}
	return address, true
}

func refuseOpenReservation(ctx context.Context, tx *sql.Tx, taskID int64) error {
	var unresolved int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_intents WHERE task_id=? AND (state IN ('dispatching','ambiguous') OR outcome IN ('hc-terminal','hc-terminal-rejected','holding','claimed','opened'))`, taskID).Scan(&unresolved)
	if err != nil {
		return err
	}
	if unresolved != 0 {
		return ErrUnresolvedLaunch
	}
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_selections WHERE task_id=? AND reservation_state IN ('reserved','active','uncertain') AND reservation_id NOT IN (SELECT reservation_id FROM work_intents WHERE task_id=? AND reservation_id<>'' AND ((state='reconciled_lost' AND outcome='finished') OR (state='rejected' AND outcome='rejected') OR (state='started' AND outcome='finished')))`, taskID, taskID).Scan(&unresolved)
	if err != nil {
		return err
	}
	if unresolved != 0 {
		return ErrUnresolvedLaunch
	}
	var attempt string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(admission_attempt,'') FROM work_selections WHERE task_id=? AND (admission_attempt LIKE '%"pending_effect":"uncertain"%' OR admission_attempt LIKE '%"effect:%') LIMIT 1`, taskID).Scan(&attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrUnresolvedLaunch
}

func (s *Store) ReconcileLaunch(ctx context.Context, intentID int64, listOK bool, found []ListedTerminal, qualified ...ListedTerminal) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID int64
	var ordinal int64
	var state, address, name, host, reservationID string
	var outcome, coreID string
	var generation int
	err = tx.QueryRowContext(ctx, `SELECT task_id,ordinal,state,hc_address,name,original_host,outcome,reservation_id,original_core_id,original_core_generation FROM work_intents WHERE id=?`, intentID).Scan(&taskID, &ordinal, &state, &address, &name, &host, &outcome, &reservationID, &coreID, &generation)
	if err != nil {
		return err
	}
	if state != "dispatching" && state != "ambiguous" && state != "started" {
		return nil
	}
	original := WorkIntent{Name: name, OriginalHost: host, OriginalCoreID: coreID, OriginalCoreGeneration: generation, Address: address, Ordinal: ordinal}
	found = append([]ListedTerminal(nil), found...)
	for i := range found {
		if !found[i].Terminal {
			continue
		}
		lead := found[i]
		found[i].Terminal = false
		for _, observed := range qualified {
			if observed.Terminal && !observed.Live && TerminalIdentityMatches(original, taskID, observed) && TerminalLeadConsistent(lead, observed) {
				found[i] = observed
				break
			}
		}
	}
	if outcome == "hc-terminal" || outcome == "hc-terminal-rejected" {
		if address == "" && listOK {
			if foundAddress, ok := UncontradictedTerminalAddress(name, taskID, ordinal, found); ok {
				if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET hc_address=? WHERE id=? AND hc_address=''`, foundAddress, intentID); err != nil {
					return err
				}
			}
		}
		return tx.Commit()
	}
	if !listOK && outcome == "matched-live" {
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='list-failed' WHERE id=?`, intentID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if state == "ambiguous" && address != "" {
		if !listOK {
			return tx.Commit()
		}
		var terminated *ListedTerminal
		var liveMatch *ListedTerminal
		var unknown *ListedTerminal
		for _, item := range found {
			if item.Address != address {
				continue
			}
			if item.Live {
				if liveMatch != nil {
					return tx.Commit()
				}
				matched := item
				liveMatch = &matched
				continue
			}
			if !item.Terminal {
				if unknown != nil {
					return tx.Commit()
				}
				matched := item
				unknown = &matched
				continue
			}
			if terminated != nil {
				return tx.Commit()
			}
			matched := item
			terminated = &matched
		}
		classes := 0
		if liveMatch != nil {
			classes++
		}
		if terminated != nil {
			classes++
		}
		if unknown != nil {
			classes++
		}
		if outcome == "rejected" && !(classes == 1 && terminated != nil) {
			return tx.Commit()
		}
		if classes != 1 {
			if outcome == "matched-live" {
				if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='list-empty' WHERE id=?`, intentID); err != nil {
					return err
				}
			}
			return tx.Commit()
		}
		if liveMatch != nil {
			if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='dispatching', outcome='matched-live', hc_address=?, hc_host=? WHERE id=?`, liveMatch.Address, liveMatch.Host, intentID); err != nil {
				return err
			}
			return tx.Commit()
		}
		if unknown != nil {
			if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='unknown-list', hc_address=? WHERE id=?`, unknown.Address, intentID); err != nil {
				return err
			}
			return tx.Commit()
		}
		if terminated == nil {
			return tx.Commit()
		}
		if outcome == "rejected" {
			return clearRejectedAttempt(ctx, tx, taskID, intentID)
		}
		if reservationID != "" {
			return tx.Commit()
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='reconciled_lost', outcome='finished' WHERE id=?`, intentID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_writers SET claimed=0 WHERE task_id=? AND intent_id=?`, taskID, intentID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if !listOK {
		if outcome == "pending" || outcome == "pending-live" {
			return tx.Commit()
		}
		if state != "ambiguous" {
			if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='list-failed' WHERE id=?`, intentID); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	var matches []ListedTerminal
	for _, item := range found {
		byAddress := address != "" && item.Address == address
		byLabel := address == "" && name != "" && item.Name == name && item.TaskID == taskID && item.Attempt == ordinal
		if byAddress || byLabel {
			matches = append(matches, item)
		}
	}
	if (outcome == "pending" || outcome == "pending-live") && len(matches) != 1 {
		return tx.Commit()
	}
	if len(matches) > 1 {
		_, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='multiple-matches' WHERE id=?`, intentID)
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	if len(matches) == 1 && matches[0].Live {
		match := matches[0]
		if outcome == "rejected" {
			return tx.Commit()
		}
		if state == "started" && address == match.Address {
			if outcome == "pending" {
				if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET outcome='pending-live' WHERE id=? AND outcome='pending'`, intentID); err != nil {
					return err
				}
			}
			return tx.Commit()
		}
		next := "ambiguous"
		if state == "dispatching" || state == "ambiguous" {
			next = "dispatching"
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state=?, outcome='matched-live', hc_address=?, hc_host=? WHERE id=?`, next, match.Address, match.Host, intentID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if len(matches) == 1 && !matches[0].Live && !matches[0].Terminal {
		if outcome == "rejected" {
			return tx.Commit()
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='unknown-list', hc_address=? WHERE id=?`, matches[0].Address, intentID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if len(matches) == 1 && matches[0].Terminal {
		match := matches[0]
		if address == "" {
			foundAddress, ok := UncontradictedTerminalAddress(name, taskID, ordinal, found)
			if !ok || foundAddress == "" || foundAddress != match.Address {
				return tx.Commit()
			}
		}
		if outcome == "rejected" {
			return clearRejectedAttempt(ctx, tx, taskID, intentID)
		}
		if reservationID != "" {
			if address == "" && match.Address != "" {
				if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET hc_address=? WHERE id=? AND hc_address=''`, match.Address, intentID); err != nil {
					return err
				}
			}
			return tx.Commit()
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='reconciled_lost', hc_address=?, outcome='finished' WHERE id=?`, match.Address, intentID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO work_writers(task_id,intent_id,address,claimed) VALUES(?,?,?,0) ON CONFLICT(task_id) DO UPDATE SET intent_id=excluded.intent_id, address=excluded.address, claimed=0`, taskID, intentID, match.Address); err != nil {
			return err
		}
		if err = noteBoard(ctx, tx, taskID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if address != "" {
		if outcome == "matched-live" {
			if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='list-empty' WHERE id=?`, intentID); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='list-empty' WHERE id=?`, intentID); err != nil {
		return err
	}
	return tx.Commit()
}

func clearRejectedAttempt(ctx context.Context, tx *sql.Tx, _, intentID int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='rejected' WHERE id=?`, intentID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) FinishRejectedAttempt(ctx context.Context, intentID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID int64
	var outcome, reservationID string
	if err = tx.QueryRowContext(ctx, `SELECT task_id, outcome, reservation_id FROM work_intents WHERE id=?`, intentID).Scan(&taskID, &outcome, &reservationID); err != nil {
		return err
	}
	if outcome != "rejected" && outcome != "hc-terminal-rejected" {
		return errors.New("rejected attempt is not confirmed")
	}
	if reservationID != "" {
		var held string
		err = tx.QueryRowContext(ctx, `SELECT reservation_state FROM work_selections WHERE task_id=? AND reservation_id=?`, taskID, reservationID).Scan(&held)
		if err != nil || (held != "failed" && held != "released" && held != "settled") {
			return errors.New("rejected attempt is not confirmed")
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='rejected', outcome='rejected' WHERE id=? AND outcome IN ('rejected','hc-terminal-rejected')`, intentID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_writers SET claimed=0 WHERE task_id=? AND intent_id=?`, taskID, intentID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) UnclaimWriter(ctx context.Context, intentID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE work_writers SET claimed=0 WHERE intent_id=?`, intentID)
	return err
}

func (s *Store) UnresolvePublication(ctx context.Context, intentID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='unresolved' WHERE id=? AND state='started' AND outcome IN ('pending','pending-live')`, intentID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_writers SET claimed=0 WHERE intent_id=? AND claimed=0`, intentID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ApplyStatus(ctx context.Context, intentID int64, known bool, status string, finished bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID int64
	var lifecycle string
	err = tx.QueryRowContext(ctx, `SELECT work_intents.task_id, work_tasks.lifecycle FROM work_intents JOIN work_tasks ON work_tasks.id=work_intents.task_id WHERE work_intents.id=?`, intentID).Scan(&taskID, &lifecycle)
	if err != nil {
		return err
	}
	if lifecycle == "done" || lifecycle == "dropped" {
		return tx.Commit()
	}
	if known {
		activity := ""
		switch status {
		case "working":
			activity = "running"
		case "idle":
			activity = "idle"
		case "done":
			activity = "idle"
		case "blocked", "error":
			activity = "interrupted"
		}
		if activity != "" {
			if _, err = tx.ExecContext(ctx, `UPDATE work_tasks SET activity=?, revision=revision+1 WHERE id=? AND lifecycle='active'`, activity, taskID); err != nil {
				return err
			}
		}
	}
	if finished {
		if _, err = tx.ExecContext(ctx, `UPDATE work_writers SET claimed=0 WHERE task_id=? AND intent_id=?`, taskID, intentID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET outcome='finished' WHERE id=? AND state='started'`, intentID); err != nil {
			return err
		}
	}
	if err = noteBoard(ctx, tx, taskID); err != nil {
		return err
	}
	return tx.Commit()
}

func validateLaunch(spec LaunchSpec) error {
	switch spec.Harness {
	case "codex", "devin", "grok":
	default:
		return fmt.Errorf("%w: unsupported harness", ErrLaunchRefused)
	}
	if spec.Profile == "" || spec.Cwd == "" || len(spec.Argv) == 0 {
		return fmt.Errorf("%w: profile, cwd and argv are required", ErrLaunchRefused)
	}
	switch spec.Parentage {
	case "no_parent":
		if spec.ParentAddress != "" {
			return fmt.Errorf("%w: no_parent cannot name a parent", ErrLaunchRefused)
		}
	case "outlive_parent", "qualified_parent":
		if spec.ParentAddress == "" {
			return fmt.Errorf("%w: parent address is required", ErrLaunchRefused)
		}
	default:
		return fmt.Errorf("%w: parentage must outlive a short-lived launcher", ErrLaunchRefused)
	}
	templateArgv := len(spec.Argv) > 0 && len(spec.Argv) <= 2 && spec.Argv[0] == spec.Profile
	if spec.TemplateVerified && templateArgv {
		if spec.VerifiedHarness == "" || spec.VerifiedHarness != spec.Harness || spec.VerifiedCommand == "" {
			return fmt.Errorf("%w: argv must name the harness or its verified template", ErrLaunchRefused)
		}
		return nil
	}
	token, err := commandToken(spec.Argv)
	if err != nil {
		return err
	}
	if token != "" && filepath.Base(token) == spec.Harness {
		if spec.Harness == "codex" && !flagAfterToken(spec.Argv, token, "--no-daemon") {
			return fmt.Errorf("%w: codex requires --no-daemon", ErrLaunchRefused)
		}
		return nil
	}
	if templateArgv && templateMatches(spec) {
		return nil
	}
	return fmt.Errorf("%w: argv must name the harness or its verified template", ErrLaunchRefused)
}

func (s *Store) MarkFirstSent(ctx context.Context, intentID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE work_intents SET first_sent=1 WHERE id=?`, intentID)
	return err
}

func commandToken(argv []string) (string, error) {
	if len(argv) == 0 {
		return "", nil
	}
	if filepath.Base(argv[0]) != "env" {
		if strings.Contains(argv[0], "=") || strings.HasPrefix(argv[0], "-") {
			return "", fmt.Errorf("%w: argv must name the harness or its verified template", ErrLaunchRefused)
		}
		return argv[0], nil
	}
	i := 1
	assigned := false
	for i < len(argv) {
		arg := argv[i]
		if arg == "-i" || arg == "--" || strings.HasPrefix(arg, "--") {
			return "", fmt.Errorf("%w: argv must name the harness or its verified template", ErrLaunchRefused)
		}
		if arg == "-u" {
			if assigned || i+1 >= len(argv) || !envName(argv[i+1]) || hcIdentity(argv[i+1]) {
				return "", fmt.Errorf("%w: argv must name the harness or its verified template", ErrLaunchRefused)
			}
			i += 2
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return "", fmt.Errorf("%w: argv must name the harness or its verified template", ErrLaunchRefused)
		}
		name, _, ok := strings.Cut(arg, "=")
		if ok && envName(name) {
			if hcIdentity(name) {
				return "", fmt.Errorf("%w: argv must name the harness or its verified template", ErrLaunchRefused)
			}
			assigned = true
			i++
			continue
		}
		break
	}
	if i >= len(argv) {
		return "", fmt.Errorf("%w: argv must name the harness or its verified template", ErrLaunchRefused)
	}
	return argv[i], nil
}

func envName(name string) bool {
	if name == "" || strings.HasPrefix(name, "-") {
		return false
	}
	for _, r := range name {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func hcIdentity(name string) bool {
	switch name {
	case "HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SCOPE":
		return true
	default:
		return false
	}
}

func flagAfterToken(argv []string, token, flag string) bool {
	seen := false
	for _, arg := range argv {
		if !seen {
			if arg == token {
				seen = true
			}
			continue
		}
		if arg == flag {
			return true
		}
	}
	return false
}

func templateMatches(spec LaunchSpec) bool {
	command, ok := readTemplate(spec.Profile)
	if !ok {
		return false
	}
	fields, err := splitCommand(command)
	if err != nil {
		return false
	}
	token, err := commandToken(fields)
	if err != nil || token == "" || filepath.Base(token) != spec.Harness {
		return false
	}
	return spec.Harness != "codex" || flagAfterToken(fields, token, "--no-daemon")
}

func TemplateCommand(profile string) (string, bool) {
	return readTemplate(profile)
}

func readBoundedFile(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > 2<<20 {
		return nil, errors.New("template must be a regular file within 2 MiB")
	}
	body, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil || int64(len(body)) != info.Size() {
		return nil, errors.New("template must be a regular file within 2 MiB")
	}
	return body, nil
}

func readTemplate(profile string) (command string, ok bool) {
	if profile == "" || strings.Contains(profile, "/") || strings.Contains(profile, "..") {
		return "", false
	}
	for _, dir := range templateDirs() {
		body, err := readBoundedFile(filepath.Join(dir, profile+".md"))
		if err != nil {
			continue
		}
		command, ok = frontMatter(string(body))
		if ok {
			return command, true
		}
	}
	return "", false
}

func templateDirs() []string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return []string{filepath.Join(dir, "herdr-core", "templates")}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{filepath.Join(home, ".config", "herdr-core", "templates")}
}

func frontMatter(body string) (command string, ok bool) {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if !strings.HasPrefix(body, "---\n") {
		return "", false
	}
	rest := strings.TrimPrefix(body, "---\n")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", false
	}
	command = ""
	for _, line := range strings.Split(rest[:end], "\n") {
		key, value, found := strings.Cut(line, ":")
		if !found || strings.TrimSpace(key) != "command" {
			continue
		}
		command = strings.TrimSpace(value)
		if len(command) >= 2 {
			edge := command[0]
			if (edge == '"' || edge == '\'') && command[len(command)-1] == edge {
				command = command[1 : len(command)-1]
			}
		}
	}
	return command, command != ""
}

func CommandFields(command string) ([]string, error) {
	return splitCommand(command)
}

func splitCommand(command string) ([]string, error) {
	var args []string
	var word strings.Builder
	var quote byte
	escaped := false
	started := false
	flush := func() {
		args = append(args, word.String())
		word.Reset()
		started = false
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		if quote == 0 && (c == ' ' || c == '\t') {
			if started {
				flush()
			}
			continue
		}
		started = true
		if escaped {
			word.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote == 0 && (c == '\'' || c == '"') {
			quote = c
			continue
		}
		if quote != 0 && c == quote {
			quote = 0
			continue
		}
		word.WriteByte(c)
	}
	if quote != 0 || escaped {
		return nil, errors.New("unclosed command quote")
	}
	if started {
		flush()
	}
	return args, nil
}

type rowTask struct {
	Lifecycle        string
	StartPolicy      string
	BacklogSince     int64
	StartedAt        int64
	ClosureEvidence  string
	ClosureAuthority string
}

func (s *Store) mutate(ctx context.Context, space string, id, now int64, fn func(*sql.Tx, *rowTask) error) (WorkTask, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkTask{}, err
	}
	defer tx.Rollback()
	task, err := lockTask(ctx, tx, space, id)
	if err != nil {
		return WorkTask{}, err
	}
	if err = fn(tx, &task); err != nil {
		return WorkTask{}, err
	}
	if err = noteBoard(ctx, tx, id); err != nil {
		return WorkTask{}, err
	}
	if err = tx.Commit(); err != nil {
		return WorkTask{}, err
	}
	return s.InspectTask(ctx, space, id, now)
}

func lockTask(ctx context.Context, tx *sql.Tx, space string, id int64) (rowTask, error) {
	var task rowTask
	var since sql.NullInt64
	var started sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT lifecycle,start_policy,backlog_since,started_at,closure_evidence,closure_authority FROM work_tasks JOIN spaces ON spaces.id=work_tasks.space_id WHERE work_tasks.id=? AND spaces.name=?`, id, space).Scan(&task.Lifecycle, &task.StartPolicy, &since, &started, &task.ClosureEvidence, &task.ClosureAuthority)
	if errors.Is(err, sql.ErrNoRows) {
		return task, errors.New("task not found")
	}
	if err != nil {
		return task, err
	}
	if since.Valid {
		task.BacklogSince = since.Int64
	}
	if started.Valid {
		task.StartedAt = started.Int64
	}
	return task, nil
}

func noteBoard(ctx context.Context, tx *sql.Tx, taskID int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO updates(space_id,sequence,kind) SELECT space_id, COALESCE((SELECT MAX(sequence) FROM updates WHERE space_id=work_tasks.space_id),0)+1, 'board' FROM work_tasks WHERE id=?`, taskID)
	return err
}

func blocks(ctx context.Context, tx *sql.Tx, id int64) (blocked, held bool, err error) {
	var openDeps, openHolds int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_dependencies JOIN work_tasks waited ON waited.id=work_dependencies.waits_on WHERE work_dependencies.task_id=? AND waited.lifecycle!='done'`, id).Scan(&openDeps)
	if err != nil {
		return false, false, err
	}
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_holds WHERE task_id=? AND released_at IS NULL`, id).Scan(&openHolds)
	return openDeps > 0, openHolds > 0, err
}
