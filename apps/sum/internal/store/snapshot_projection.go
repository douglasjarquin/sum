package store

import (
	"context"
	"database/sql"
)

func snapshotDomainTx(ctx context.Context, tx *sql.Tx, snapshot *Snapshot, space string, now int64) error {
	board := Board{Waiting: []WorkTask{}, Backlog: []WorkTask{}, Queued: []WorkTask{}, Working: []WorkTask{}, Done: []WorkTask{}, History: []WorkTask{}}
	rows, err := tx.QueryContext(ctx, `SELECT work_tasks.id FROM work_tasks JOIN spaces ON spaces.id=work_tasks.space_id WHERE spaces.name=? ORDER BY work_tasks.id`, space)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		task, taskErr := readTask(ctx, tx, space, id, now)
		if taskErr != nil {
			return taskErr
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
	snapshot.Board = &board

	snapshot.Results = []Result{}
	resultRows, err := tx.QueryContext(ctx, `SELECT `+resultColumns+` FROM results JOIN spaces ON spaces.id=results.space_id WHERE spaces.name=? ORDER BY results.id DESC LIMIT 101`, space)
	if err != nil {
		return err
	}
	resultBytes := 0
	for resultRows.Next() {
		result, scanErr := scanResult(resultRows)
		if scanErr != nil {
			resultRows.Close()
			return scanErr
		}
		resultBytes += resultProjectionBytes(result)
		if len(snapshot.Results) == 100 || resultBytes > 2*1024*1024 {
			snapshot.ResultsTruncated = true
			continue
		}
		snapshot.Results = append(snapshot.Results, result)
	}
	if err = resultRows.Err(); err != nil {
		resultRows.Close()
		return err
	}
	if err = resultRows.Close(); err != nil {
		return err
	}

	snapshot.Projects = []Project{}
	projectRows, err := tx.QueryContext(ctx, `SELECT projects.name,projects.root,projects.revision FROM projects JOIN spaces ON spaces.id=projects.space_id WHERE spaces.name=? ORDER BY projects.name`, space)
	if err != nil {
		return err
	}
	for projectRows.Next() {
		var project Project
		if err = projectRows.Scan(&project.Name, &project.Root, &project.Revision); err != nil {
			projectRows.Close()
			return err
		}
		snapshot.Projects = append(snapshot.Projects, project)
	}
	if err = projectRows.Err(); err != nil {
		projectRows.Close()
		return err
	}
	if err = projectRows.Close(); err != nil {
		return err
	}

	snapshot.SkillSources = []SkillSource{}
	skillRows, err := tx.QueryContext(ctx, `SELECT `+skillSourceColumns+` FROM skill_sources JOIN spaces ON spaces.id=skill_sources.space_id WHERE spaces.name=? AND (skill_sources.scope='space' OR EXISTS (SELECT 1 FROM projects WHERE projects.space_id=skill_sources.space_id AND projects.root=skill_sources.root)) ORDER BY skill_sources.name`, space)
	if err != nil {
		return err
	}
	for skillRows.Next() {
		source, scanErr := scanSkillSource(skillRows)
		if scanErr != nil {
			skillRows.Close()
			return scanErr
		}
		snapshot.SkillSources = append(snapshot.SkillSources, source)
	}
	if err = skillRows.Err(); err != nil {
		skillRows.Close()
		return err
	}
	if err = skillRows.Close(); err != nil {
		return err
	}

	snapshot.Views = []View{}
	viewRows, err := tx.QueryContext(ctx, `SELECT `+viewColumns+` FROM views JOIN spaces ON spaces.id=views.space_id WHERE spaces.name=? ORDER BY views.name`, space)
	if err != nil {
		return err
	}
	for viewRows.Next() {
		view, scanErr := scanView(viewRows)
		if scanErr != nil {
			viewRows.Close()
			return scanErr
		}
		snapshot.Views = append(snapshot.Views, view)
	}
	if err = viewRows.Err(); err != nil {
		viewRows.Close()
		return err
	}
	if err = viewRows.Close(); err != nil {
		return err
	}
	return nil
}
