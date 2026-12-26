package db

import (
	"context"
	"database/sql"
	"errors"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"strconv"
	"strings"
	"unicode/utf8"
)

func taskFamilyTx(ctx context.Context, tx *sql.Tx, taskID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE down(id,depth) AS (
			SELECT $1::text,0 UNION ALL SELECT t.id,d.depth+1 FROM space_tasks t JOIN down d ON t.parent_task_id=d.id WHERE d.depth<64)
		SELECT id FROM down ORDER BY depth,id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (db *Database) MoveSpaceTask(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskMoveInput) (*SpaceTask, error) {
	target := strings.TrimSpace(input.TeamID)
	if target == "" || (input.Status != "" && !taskStatuses[input.Status]) {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceTask
	moved := []*SpaceTask{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var fromTeam, fromKey, status, parent string
		var number int64
		err = tx.QueryRowContext(ctx, `SELECT t.team_id,team.key,t.number,t.status,COALESCE(t.parent_task_id,'') FROM space_tasks t
			JOIN space_teams team ON team.id=t.team_id WHERE t.space_id=$1 AND t.id=$2 FOR UPDATE OF t`, spaceID, taskID).Scan(&fromTeam, &fromKey, &number, &status, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if target == fromTeam {
			return ErrSpaceInvalid
		}
		if err := requireTeamVisibleTx(ctx, tx, userID, target); err != nil {
			return err
		}
		var toName string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM space_teams WHERE space_id=$1 AND id=$2 AND archived_at IS NULL FOR UPDATE`, spaceID, target).Scan(&toName); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if input.Status != "" {
			status = input.Status
		}
		family, err := taskFamilyTx(ctx, tx, taskID)
		if err != nil {
			return err
		}
		for i, id := range family {
			var next int64
			if err := tx.QueryRowContext(ctx, `UPDATE space_teams SET next_number=next_number+1 WHERE id=$1 RETURNING next_number-1`, target).Scan(&next); err != nil {
				return err
			}
			var itemStatus string
			var itemNumber int64
			if err := tx.QueryRowContext(ctx, `SELECT status,number FROM space_tasks WHERE id=$1`, id).Scan(&itemStatus, &itemNumber); err != nil {
				return err
			}
			if i == 0 {
				itemStatus = status
			}
			if itemStatus, err = landingStatusTx(ctx, tx, target, userID, itemStatus); err != nil {
				return err
			}
			rank, err := taskRankLastTx(ctx, tx, target, itemStatus)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET team_id=$2,number=$3,status=$4,rank=$5,
				parent_task_id=CASE WHEN id=$6 THEN NULL ELSE parent_task_id END,
				column_id=(SELECT c.id FROM space_team_columns c WHERE c.team_id=$2 AND c.kind=$4 ORDER BY c.position,c.id LIMIT 1),
				cycle_id=NULL,
				project_id=CASE WHEN EXISTS(SELECT 1 FROM space_project_teams w WHERE w.project_id=space_tasks.project_id AND w.team_id=$2) THEN project_id END,
				milestone_id=CASE WHEN EXISTS(SELECT 1 FROM space_project_teams w WHERE w.project_id=space_tasks.project_id AND w.team_id=$2) THEN milestone_id END,
				completed_at=CASE WHEN $7 THEN COALESCE(completed_at,now()) END,revision=revision+1,updated_at=now() WHERE id=$1`,
				id, target, next, itemStatus, rank, taskID, taskClosed(itemStatus)); err != nil {
				return err
			}
			if err := recordTaskActivityTx(ctx, tx, spaceID, id, userID, "moved", map[string]any{"from": fromKey + "-" + strconv.FormatInt(itemNumber, 10), "to_team": toName}); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_field_values WHERE task_id=ANY($1)`, pq.Array(family)); err != nil {
			return err
		}
		if err := fillRequiredFieldsTx(ctx, tx, target, family); err != nil {
			return err
		}
		if err := unassignOutsidersTx(ctx, tx, spaceID, target, userID); err != nil {
			return err
		}
		for _, id := range family {
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "task.removed", id, map[string]any{"task_id": id, "team_id": fromTeam}); err != nil {
				return err
			}
		}
		for _, id := range family {
			item, err := spaceTaskTx(ctx, tx, access, userID, spaceID, id)
			if err != nil {
				return err
			}
			moved = append(moved, item)
			if err := recordTaskEventTx(ctx, tx, spaceID, userID, "task.updated", item); err != nil {
				return err
			}
		}
		out = moved[0]
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DuplicateSpaceTask(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskDuplicateInput) (*SpaceTask, error) {
	var out *SpaceTask
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireSpaceTaskRoomTx(ctx, tx, spaceID); err != nil {
			return err
		}
		source, err := spaceTaskTx(ctx, tx, access, userID, spaceID, taskID)
		if err != nil {
			return err
		}
		title := input.Title
		if strings.TrimSpace(title) == "" {
			title = source.Title + " (copy)"
			if utf8.RuneCountInString(title) > 240 {
				title = source.Title
			}
		}
		if title, err = normalizeTaskTitle(title); err != nil {
			return err
		}
		var number int64
		if err := tx.QueryRowContext(ctx, `UPDATE space_teams SET next_number=next_number+1 WHERE id=$1 RETURNING next_number-1`, source.TeamID).Scan(&number); err != nil {
			return err
		}
		rank, err := taskRankAfterTx(ctx, tx, source.TeamID, source.Status, source.ID, "")
		if err != nil {
			return err
		}
		id := "space_task_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_tasks(id,space_id,team_id,number,title,description,status,priority,rank,
				assignee_user_id,start_on,due_on,parent_task_id,created_by_user_id,completed_at,column_id,project_id,milestone_id,cycle_id,estimate)
			SELECT $1,space_id,team_id,$2,$3,description,status,priority,$4,assignee_user_id,start_on,due_on,parent_task_id,$5,
				CASE WHEN status IN ('done','canceled') THEN now() END,column_id,project_id,milestone_id,cycle_id,estimate FROM space_tasks WHERE id=$6`,
			id, number, title, rank, userID, taskID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_label_links(space_id,task_id,label_id) SELECT space_id,$1,label_id FROM space_task_label_links WHERE task_id=$2`, id, taskID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_task_field_values(space_id,task_id,field_id,value) SELECT space_id,$1,field_id,value FROM space_task_field_values WHERE task_id=$2`, id, taskID); err != nil {
			return err
		}
		if err := subscribeTx(ctx, tx, spaceID, id, userID, source.AssigneeUserID); err != nil {
			return err
		}
		if err := fillRequiredFieldsTx(ctx, tx, source.TeamID, []string{id}); err != nil {
			return err
		}
		if err := recordTaskActivityTx(ctx, tx, spaceID, id, userID, "created", map[string]any{"copied_from": source.Key}); err != nil {
			return err
		}
		if out, err = spaceTaskTx(ctx, tx, access, userID, spaceID, id); err != nil {
			return err
		}
		return recordTaskEventTx(ctx, tx, spaceID, userID, "task.created", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
