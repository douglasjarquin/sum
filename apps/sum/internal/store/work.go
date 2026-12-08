package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	Intents          []WorkIntent   `json:"intents,omitempty"`
	Reports          []WorkReport   `json:"reports,omitempty"`
	Decisions        []WorkDecision `json:"decisions,omitempty"`
	Revision         int64          `json:"revision"`
}

type WorkWriter struct {
	IntentID int64  `json:"intent_id"`
	Address  string `json:"address"`
	Claimed  bool   `json:"claimed"`
}

type WorkIntent struct {
	ID           int64    `json:"id"`
	Ordinal      int64    `json:"ordinal"`
	Profile      string   `json:"profile"`
	Harness      string   `json:"harness"`
	Argv         []string `json:"argv"`
	Parentage    string   `json:"parentage"`
	Parent       string   `json:"parent_address,omitempty"`
	Cwd          string   `json:"cwd"`
	State        string   `json:"state"`
	Address      string   `json:"hc_address,omitempty"`
	Host         string   `json:"hc_host,omitempty"`
	Workspace    string   `json:"workspace,omitempty"`
	Conversation string   `json:"conversation,omitempty"`
	Model        string   `json:"model,omitempty"`
	Account      string   `json:"account,omitempty"`
	Outcome      string   `json:"outcome,omitempty"`
	FirstSent    bool     `json:"first_sent,omitempty"`
	Name         string   `json:"name"`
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

type Board struct {
	Waiting []WorkTask `json:"waiting"`
	Backlog []WorkTask `json:"backlog"`
	Queued  []WorkTask `json:"queued"`
	Working []WorkTask `json:"working"`
	Done    []WorkTask `json:"done"`
	History []WorkTask `json:"history"`
}

type LaunchSpec struct {
	Profile       string
	Harness       string
	Argv          []string
	Parentage     string
	ParentAddress string
	Cwd           string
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
		var unresolved int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_intents WHERE task_id=? AND state IN ('dispatching','ambiguous')`, id).Scan(&unresolved)
		if err != nil {
			return err
		}
		if unresolved != 0 {
			return ErrUnresolvedLaunch
		}
		var claimed int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_writers WHERE task_id=? AND claimed=1`, id).Scan(&claimed); err != nil {
			return err
		}
		if claimed != 0 {
			return ErrWriterClaimed
		}
		_, err = tx.ExecContext(ctx, `UPDATE work_tasks SET lifecycle='done', activity='', closed_at=?, closure_evidence=?, closure_authority=?, backlog_since=NULL, revision=revision+1 WHERE id=?`, now, evidence, authority, id)
		return err
	})
}

func (s *Store) DropTask(ctx context.Context, space string, id, now int64) (WorkTask, error) {
	return s.mutate(ctx, space, id, now, func(tx *sql.Tx, task *rowTask) error {
		if task.Lifecycle != "open" && task.Lifecycle != "active" {
			return ErrNotStartable
		}
		var unresolved int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_intents WHERE task_id=? AND state IN ('dispatching','ambiguous')`, id).Scan(&unresolved); err != nil {
			return err
		}
		if unresolved != 0 {
			return ErrUnresolvedLaunch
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
	encoded, err := json.Marshal(spec.Argv)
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
	name := "w" + strconv.FormatInt(id, 10) + "-" + strconv.FormatInt(ordinal, 10)
	if len(name) > 32 {
		return intent, errors.New("launch name exceeds the HC name limit")
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO work_intents(task_id,ordinal,profile,harness,argv_json,parentage,parent_address,cwd,state,name) VALUES(?,?,?,?,?,?,?,?,'dispatching',?)`, id, ordinal, spec.Profile, spec.Harness, string(encoded), spec.Parentage, spec.ParentAddress, spec.Cwd, name)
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
	intent = WorkIntent{ID: intentID, Ordinal: ordinal, Profile: spec.Profile, Harness: spec.Harness, Argv: spec.Argv, Parentage: spec.Parentage, Parent: spec.ParentAddress, Cwd: spec.Cwd, State: "dispatching", Name: name}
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
}

func (s *Store) RecordLaunch(ctx context.Context, intentID int64, record LaunchRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID int64
	var state string
	err = tx.QueryRowContext(ctx, `SELECT task_id,state FROM work_intents WHERE id=?`, intentID).Scan(&taskID, &state)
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
		firstSent := 0
		if record.FirstSent {
			firstSent = 1
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='started', hc_address=?, hc_host=?, workspace=?, conversation=?, model=?, account=?, first_sent=?, outcome='started' WHERE id=?`, record.Address, record.Host, record.Workspace, record.Conversation, record.Model, record.Account, firstSent, intentID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO work_writers(task_id,intent_id,address,claimed) VALUES(?,?,?,1) ON CONFLICT(task_id) DO UPDATE SET intent_id=excluded.intent_id, address=excluded.address, claimed=1`, taskID, intentID, record.Address); err != nil {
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
	default:
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='ambiguous', outcome='ambiguous' WHERE id=?`, intentID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type ListedTerminal struct {
	Address string
	Name    string
	Live    bool
	TaskID  int64
	Attempt int64
}

func (s *Store) ReconcileLaunch(ctx context.Context, intentID int64, listOK bool, found []ListedTerminal) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var taskID, ordinal int64
	var state, name, address string
	err = tx.QueryRowContext(ctx, `SELECT task_id,ordinal,state,name,hc_address FROM work_intents WHERE id=?`, intentID).Scan(&taskID, &ordinal, &state, &name, &address)
	if err != nil {
		return err
	}
	if state != "dispatching" && state != "ambiguous" && state != "started" {
		return nil
	}
	if !listOK {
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
		byLabel := address == "" && item.Name == name && item.TaskID == taskID && item.Attempt == ordinal
		if byAddress || byLabel {
			matches = append(matches, item)
		}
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
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='started', hc_address=?, outcome='reconciled' WHERE id=?`, match.Address, intentID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO work_writers(task_id,intent_id,address,claimed) VALUES(?,?,?,1) ON CONFLICT(task_id) DO UPDATE SET intent_id=excluded.intent_id, address=excluded.address, claimed=1`, taskID, intentID, match.Address); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_tasks SET activity='running', revision=revision+1 WHERE id=? AND lifecycle='active'`, taskID); err != nil {
			return err
		}
		if err = noteBoard(ctx, tx, taskID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if len(matches) == 1 && !matches[0].Live {
		match := matches[0]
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
		if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='reconciled_lost', outcome='lost' WHERE id=?`, intentID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE work_writers SET claimed=0 WHERE task_id=? AND intent_id=?`, taskID, intentID); err != nil {
			return err
		}
		if err = noteBoard(ctx, tx, taskID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if _, err = tx.ExecContext(ctx, `UPDATE work_intents SET state='reconciled_nonstart', outcome='nonstart' WHERE id=?`, intentID); err != nil {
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
	if len(spec.Argv) > 0 && len(spec.Argv) <= 2 && spec.Argv[0] == spec.Profile && templateMatches(spec) {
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

func readTemplate(profile string) (command string, ok bool) {
	if profile == "" || strings.Contains(profile, "/") || strings.Contains(profile, "..") {
		return "", false
	}
	for _, dir := range templateDirs() {
		body, err := os.ReadFile(filepath.Join(dir, profile+".md"))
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

func containsExact(argv []string, flag string) bool {
	for _, arg := range argv {
		if arg == flag {
			return true
		}
	}
	return false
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
