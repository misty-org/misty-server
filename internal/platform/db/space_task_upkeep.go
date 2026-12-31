package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// upkeepBatch is how many tasks one pass closes or archives, so that a team that turns a rule on is caught up in steps.
const upkeepBatch = 200

// tellOfTaskTx tells of a task whose own row stayed as it is, such as one that another task no longer holds up.
func tellOfTaskTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, taskID string) error {
	task, err := spaceTaskRowForEventTx(ctx, tx, spaceID, taskID)
	if err != nil {
		return err
	}
	return recordTaskEventTx(ctx, tx, spaceID, actorID, "task.updated", task)
}

// changeTaskTx changes a task that follows from another change, and tells of it.
func changeTaskTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, actorID string, input SpaceTaskInput) error {
	if err := applySpaceTaskInputTx(ctx, tx, spaceID, taskID, actorID, input, true); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET revision=revision+1,updated_at=now() WHERE id=$1`, taskID); err != nil {
		return err
	}
	return tellOfTaskTx(ctx, tx, spaceID, actorID, taskID)
}

// tellBlockedTx tells of the tasks on the other side of what a task blocks, or is blocked by.
func tellBlockedTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, actorID string) error {
	others, err := idsTx(ctx, tx, `SELECT CASE WHEN source_task_id=$2 THEN target_task_id ELSE source_task_id END FROM space_task_relations
		WHERE space_id=$1 AND kind='blocks' AND (source_task_id=$2 OR target_task_id=$2)`, spaceID, taskID)
	if err != nil {
		return err
	}
	for _, other := range others {
		if err := tellOfTaskTx(ctx, tx, spaceID, actorID, other); err != nil {
			return err
		}
	}
	return nil
}

// finishFamilyTx finishes the subtasks of a finished task, and the task above it once nothing under that is open, where their
// team wants that.
func finishFamilyTx(ctx context.Context, tx *sql.Tx, spaceID, taskID, teamID, parentID, actorID, status string) error {
	var parents, subtasks bool
	if err := tx.QueryRowContext(ctx, `SELECT close_parents,close_subtasks FROM space_teams WHERE id=$1`, teamID).Scan(&parents, &subtasks); err != nil {
		return err
	}
	done := "done"
	if subtasks && status == done {
		open, err := idsTx(ctx, tx, `SELECT id FROM space_tasks WHERE parent_task_id=$1 AND archived_at IS NULL
			AND status NOT IN ('triage','done','canceled') ORDER BY rank,id FOR UPDATE`, taskID)
		if err != nil {
			return err
		}
		for _, id := range open {
			if err := changeTaskTx(ctx, tx, spaceID, id, actorID, SpaceTaskInput{Status: &done}); err != nil {
				return err
			}
		}
	}
	if !parents || parentID == "" {
		return nil
	}
	ready, err := idsTx(ctx, tx, `SELECT p.id FROM space_tasks p WHERE p.id=$1 AND p.archived_at IS NULL AND p.status NOT IN ('triage','done','canceled')
		AND NOT EXISTS(SELECT 1 FROM space_tasks s WHERE s.parent_task_id=p.id AND s.archived_at IS NULL AND s.status NOT IN ('done','canceled'))
		AND EXISTS(SELECT 1 FROM space_tasks s WHERE s.parent_task_id=p.id AND s.status='done') FOR UPDATE`, parentID)
	if err != nil {
		return err
	}
	for _, id := range ready {
		if err := changeTaskTx(ctx, tx, spaceID, id, actorID, SpaceTaskInput{Status: &done}); err != nil {
			return err
		}
	}
	return nil
}

// KeepUpTasks closes and archives what teams said they no longer want to see once nobody has touched it for so long. It
// answers how many tasks it changed.
func (db *Database) KeepUpTasks(ctx context.Context, now time.Time) (int, error) {
	changed := 0
	canceled, archived := "canceled", true
	passes := []struct {
		query string
		input SpaceTaskInput
	}{
		// What is planned for a cycle that isn't over, is due later or repeats is still meant to be done.
		{`SELECT t.id FROM space_tasks t JOIN space_teams team ON team.id=t.team_id
			WHERE team.close_after_months>0 AND team.archived_at IS NULL AND t.archived_at IS NULL AND t.status NOT IN ('triage','done','canceled')
				AND t.updated_at<$1::timestamptz-make_interval(months=>team.close_after_months::int) AND (t.due_on IS NULL OR t.due_on<$1::date)
				AND COALESCE(t.recurrence::text,'null')='null'
				AND NOT EXISTS(SELECT 1 FROM space_team_cycles c WHERE c.id=t.cycle_id AND c.completed_at IS NULL)
				AND NOT EXISTS(SELECT 1 FROM space_tasks s WHERE s.parent_task_id=t.id AND s.archived_at IS NULL AND s.status NOT IN ('done','canceled'))
			ORDER BY t.updated_at,t.id LIMIT $2 FOR UPDATE OF t SKIP LOCKED`, SpaceTaskInput{byRule: true, Status: &canceled}},
		// A finished subtask stays with a task that is still open, whose count it is part of.
		{`SELECT t.id FROM space_tasks t JOIN space_teams team ON team.id=t.team_id
			WHERE team.archive_after_months>0 AND team.archived_at IS NULL AND t.archived_at IS NULL AND t.status IN ('done','canceled')
				AND t.updated_at<$1::timestamptz-make_interval(months=>team.archive_after_months::int)
				AND NOT EXISTS(SELECT 1 FROM space_team_cycles c WHERE c.id=t.cycle_id AND c.completed_at IS NULL)
				AND NOT EXISTS(SELECT 1 FROM space_tasks p WHERE p.id=t.parent_task_id AND p.archived_at IS NULL AND p.status NOT IN ('done','canceled'))
			ORDER BY t.updated_at,t.id LIMIT $2 FOR UPDATE OF t SKIP LOCKED`, SpaceTaskInput{byRule: true, Archived: &archived}},
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		for _, pass := range passes {
			ids, err := idsTx(ctx, tx, pass.query, now.UTC(), upkeepBatch)
			if err != nil {
				return err
			}
			for _, id := range ids {
				var spaceID string
				if err := tx.QueryRowContext(ctx, `SELECT space_id FROM space_tasks WHERE id=$1`, id).Scan(&spaceID); err != nil {
					return err
				}
				if err := changeTaskTx(ctx, tx, spaceID, id, "", pass.input); err != nil {
					return err
				}
				changed++
			}
		}
		return nil
	})
	return changed, err
}

// SpaceTaskText is what a task's description said until someone changed it.
type SpaceTaskText struct {
	ID          int64     `json:"id"`
	ActorUserID string    `json:"actor_user_id,omitempty"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

// textSitting is how long someone's changes to a description count as one, since a description saves itself while it is typed.
const textSitting = 30 * time.Minute

// noteDescriptionTx keeps what a description said before it was changed, once for each time someone sat down to it.
func noteDescriptionTx(ctx context.Context, tx *sql.Tx, taskID, actorID, before string, note func(string, map[string]any) error) error {
	actor := BotActorFromContext(ctx)
	var same bool
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT kind='description' AND COALESCE(actor_user_id,'')=$2 AND actor_bot_id=$3 AND run_id=$4
			AND created_at>now()-make_interval(secs=>$5) FROM history WHERE task_id=$1 ORDER BY seq DESC LIMIT 1),false)`,
		taskID, actorID, actor.BotID, actor.RunID, textSitting.Seconds()).Scan(&same); err != nil || same {
		return err
	}
	return note("description", map[string]any{"from": before})
}

// SpaceTaskTexts are the earlier descriptions of a task, the newest first.
func (db *Database) SpaceTaskTexts(ctx context.Context, userID, spaceID, taskID string) ([]SpaceTaskText, error) {
	items := []SpaceTaskText{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT seq,COALESCE(actor_user_id,''),data,created_at FROM history
			WHERE space_id=$1 AND task_id=$2 AND kind='description' AND data ? 'from' ORDER BY seq DESC LIMIT 100`, spaceID, taskID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceTaskText
			var raw []byte
			if err := rows.Scan(&item.ID, &item.ActorUserID, &raw, &item.CreatedAt); err != nil {
				return err
			}
			var data struct {
				From string `json:"from"`
			}
			if err := json.Unmarshal(raw, &data); err != nil {
				return err
			}
			item.Description = data.From
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}
