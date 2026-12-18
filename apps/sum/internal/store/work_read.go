package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

func (s *Store) InspectWorkIntent(ctx context.Context, space string, id, now int64) (WorkIntent, error) {
	var intent WorkIntent
	if id <= 0 {
		return intent, errors.New("worker intent ID is required")
	}
	var taskID int64
	err := s.db.QueryRowContext(ctx, `SELECT work_intents.task_id FROM work_intents JOIN work_tasks ON work_tasks.id=work_intents.task_id JOIN spaces ON spaces.id=work_tasks.space_id WHERE work_intents.id=? AND spaces.name=?`, id, space).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return intent, errors.New("worker intent not found")
	}
	if err != nil {
		return intent, err
	}
	task, err := s.InspectTask(ctx, space, taskID, now)
	if err != nil {
		return intent, err
	}
	for _, item := range task.Intents {
		if item.ID == id {
			return item, nil
		}
	}
	return intent, errors.New("worker intent not found")
}

func (s *Store) InspectTask(ctx context.Context, space string, id, now int64) (WorkTask, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkTask{}, err
	}
	defer tx.Rollback()
	task, err := readTask(ctx, tx, space, id, now)
	if err != nil {
		return WorkTask{}, err
	}
	if err = tx.Commit(); err != nil {
		return WorkTask{}, err
	}
	return task, nil
}

func (s *Store) Board(ctx context.Context, space string, now int64) (Board, error) {
	board := Board{Waiting: []WorkTask{}, Backlog: []WorkTask{}, Queued: []WorkTask{}, Working: []WorkTask{}, Done: []WorkTask{}, History: []WorkTask{}}
	if !validSpace(space) {
		return board, errors.New("space is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return board, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT work_tasks.id FROM work_tasks JOIN spaces ON spaces.id=work_tasks.space_id WHERE spaces.name=? ORDER BY work_tasks.id`, space)
	if err != nil {
		return board, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return board, err
		}
		ids = append(ids, id)
	}
	if err = rows.Close(); err != nil {
		return board, err
	}
	if err = rows.Err(); err != nil {
		return board, err
	}
	for _, id := range ids {
		task, err := readTask(ctx, tx, space, id, now)
		if err != nil {
			return board, err
		}
		switch task.Group {
		case GroupWaiting:
			board.Waiting = append(board.Waiting, task)
		case GroupBacklog:
			board.Backlog = append(board.Backlog, task)
		case GroupQueued:
			board.Queued = append(board.Queued, task)
		case GroupWorking:
			board.Working = append(board.Working, task)
		case GroupDone:
			board.Done = append(board.Done, task)
		default:
			board.History = append(board.History, task)
		}
	}
	if err = tx.Commit(); err != nil {
		return board, err
	}
	return board, nil
}

func readTask(ctx context.Context, tx *sql.Tx, space string, id, now int64) (WorkTask, error) {
	task := WorkTask{Intents: []WorkIntent{}, Reports: []WorkReport{}, Decisions: []WorkDecision{}, WaitsOn: []WorkBlocker{}, Holds: []WorkHold{}}
	var since, started, closed sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT work_tasks.id,title,lifecycle,activity,start_policy,backlog_since,started_at,closed_at,closure_authority,closure_evidence,factory_repo,factory_issue,revision FROM work_tasks JOIN spaces ON spaces.id=work_tasks.space_id WHERE work_tasks.id=? AND spaces.name=?`, id, space).Scan(&task.ID, &task.Title, &task.Lifecycle, &task.Activity, &task.StartPolicy, &since, &started, &closed, &task.ClosureAuthority, &task.ClosureEvidence, &task.FactoryRepo, &task.FactoryIssue, &task.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return task, errors.New("task not found")
	}
	if err != nil {
		return task, err
	}
	if since.Valid {
		task.Parked = true
		task.BacklogSince = since.Int64
	}
	if started.Valid {
		task.StartedAt = started.Int64
	}
	if closed.Valid {
		task.ClosedAt = closed.Int64
	}
	var ready, held, blocked int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_decisions WHERE task_id=? AND state='ready'`, id).Scan(&ready); err != nil {
		return task, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_holds WHERE task_id=? AND released_at IS NULL`, id).Scan(&held); err != nil {
		return task, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM work_dependencies JOIN work_tasks waited ON waited.id=work_dependencies.waits_on WHERE work_dependencies.task_id=? AND waited.lifecycle!='done'`, id).Scan(&blocked); err != nil {
		return task, err
	}
	task.ReadyDecision = ready > 0
	task.Held = held > 0
	task.Blocked = blocked > 0
	task.Group = DeriveGroup(task.Lifecycle, task.Activity, task.StartPolicy, task.Parked, task.ReadyDecision, task.ClosedAt, now)
	blockerRows, err := tx.QueryContext(ctx, `SELECT waited.id,waited.title,waited.lifecycle FROM work_dependencies JOIN work_tasks waited ON waited.id=work_dependencies.waits_on WHERE work_dependencies.task_id=? AND waited.lifecycle!='done' ORDER BY waited.id`, id)
	if err != nil {
		return task, err
	}
	for blockerRows.Next() {
		var blocker WorkBlocker
		if err = blockerRows.Scan(&blocker.TaskID, &blocker.Title, &blocker.Lifecycle); err != nil {
			blockerRows.Close()
			return task, err
		}
		task.WaitsOn = append(task.WaitsOn, blocker)
	}
	if err = blockerRows.Err(); err != nil {
		blockerRows.Close()
		return task, err
	}
	if err = blockerRows.Close(); err != nil {
		return task, err
	}
	holdRows, err := tx.QueryContext(ctx, `SELECT id,reason FROM work_holds WHERE task_id=? AND released_at IS NULL ORDER BY id`, id)
	if err != nil {
		return task, err
	}
	for holdRows.Next() {
		var hold WorkHold
		if err = holdRows.Scan(&hold.ID, &hold.Reason); err != nil {
			holdRows.Close()
			return task, err
		}
		task.Holds = append(task.Holds, hold)
	}
	if err = holdRows.Err(); err != nil {
		holdRows.Close()
		return task, err
	}
	if err = holdRows.Close(); err != nil {
		return task, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,ordinal,profile,harness,argv_json,parentage,parent_address,cwd,state,hc_address,hc_host,workspace,conversation,model,account,outcome,first_sent,name,reservation_id,limits_json,command_digest,original_host,original_account,original_core_id,original_core_generation,delegation_id FROM work_intents WHERE task_id=? ORDER BY ordinal`, id)
	if err != nil {
		return task, err
	}
	for rows.Next() {
		var intent WorkIntent
		var argv, limits string
		var firstSent int
		if err = rows.Scan(&intent.ID, &intent.Ordinal, &intent.Profile, &intent.Harness, &argv, &intent.Parentage, &intent.Parent, &intent.Cwd, &intent.State, &intent.Address, &intent.Host, &intent.Workspace, &intent.Conversation, &intent.Model, &intent.Account, &intent.Outcome, &firstSent, &intent.Name, &intent.ReservationID, &limits, &intent.CommandDigest, &intent.OriginalHost, &intent.OriginalAccount, &intent.OriginalCoreID, &intent.OriginalCoreGeneration, &intent.DelegationID); err != nil {
			rows.Close()
			return task, err
		}
		intent.FirstSent = firstSent == 1
		if err = json.Unmarshal([]byte(argv), &intent.Argv); err != nil {
			rows.Close()
			return task, err
		}
		intent.Limits = json.RawMessage(limits)
		task.Intents = append(task.Intents, intent)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return task, err
	}
	if err = rows.Close(); err != nil {
		return task, err
	}
	reportRows, err := tx.QueryContext(ctx, `SELECT id,intent_id,kind,content,artifact_host,artifact_path FROM work_reports WHERE task_id=? ORDER BY id`, id)
	if err != nil {
		return task, err
	}
	for reportRows.Next() {
		var report WorkReport
		if err = reportRows.Scan(&report.ID, &report.IntentID, &report.Kind, &report.Content, &report.ArtifactHost, &report.ArtifactPath); err != nil {
			reportRows.Close()
			return task, err
		}
		task.Reports = append(task.Reports, report)
	}
	if err = reportRows.Err(); err != nil {
		reportRows.Close()
		return task, err
	}
	if err = reportRows.Close(); err != nil {
		return task, err
	}
	decisionRows, err := tx.QueryContext(ctx, `SELECT id,prompt,revision,state,answer FROM work_decisions WHERE task_id=? ORDER BY id`, id)
	if err != nil {
		return task, err
	}
	for decisionRows.Next() {
		var decision WorkDecision
		if err = decisionRows.Scan(&decision.ID, &decision.Prompt, &decision.Revision, &decision.State, &decision.Answer); err != nil {
			decisionRows.Close()
			return task, err
		}
		task.Decisions = append(task.Decisions, decision)
	}
	if err = decisionRows.Err(); err != nil {
		decisionRows.Close()
		return task, err
	}
	if err = decisionRows.Close(); err != nil {
		return task, err
	}
	var writer WorkWriter
	var claimed int
	err = tx.QueryRowContext(ctx, `SELECT intent_id,address,claimed FROM work_writers WHERE task_id=?`, id).Scan(&writer.IntentID, &writer.Address, &claimed)
	if err == nil {
		writer.Claimed = claimed == 1
		task.Writer = &writer
	} else if !errors.Is(err, sql.ErrNoRows) {
		return task, err
	}
	task.Selection, err = loadSelection(ctx, tx, id)
	if err != nil {
		return task, err
	}
	return task, nil
}
