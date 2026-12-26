package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type SpaceTaskInput struct {
	TeamID         *string            `json:"team_id"`
	Title          *string            `json:"title"`
	Description    *string            `json:"description"`
	Status         *string            `json:"status"`
	Priority       *string            `json:"priority"`
	AssigneeUserID *string            `json:"assignee_user_id"`
	ColumnID       *string            `json:"column_id"`
	Recurrence     json.RawMessage    `json:"recurrence"`
	Fields         *map[string]string `json:"fields"`
	StartOn        *string            `json:"start_on"`
	DueOn          *string            `json:"due_on"`
	ParentTaskID   *string            `json:"parent_task_id"`
	ProjectID      *string            `json:"project_id"`
	MilestoneID    *string            `json:"milestone_id"`
	CycleID        *string            `json:"cycle_id"`
	Estimate       json.RawMessage    `json:"estimate"`
	LabelIDs       *[]string          `json:"label_ids"`
	After          *string            `json:"after"`
	Archived       *bool              `json:"archived"`
	Revision       int64              `json:"revision"`
}

var ErrSpaceTaskLimit = errors.New("space task limit reached")

func recordTaskActivityTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, actorID string, kind string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	actor := BotActorFromContext(ctx)
	_, err = tx.ExecContext(ctx, `INSERT INTO space_task_activity(space_id,task_id,actor_user_id,kind,data,actor_bot_id,actor_run_id)
		VALUES($1,$2,NULLIF($3,''),$4,$5,$6,$7)`, spaceID, taskID, actorID, kind, raw, actor.BotID, actor.RunID)
	return err
}

func recordTaskEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, event string, task *SpaceTask) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, event, task.ID, map[string]any{
		"task_id": task.ID, "team_id": task.TeamID, "revision": task.Revision, "task": task,
	})
	return err
}

func requireSpaceTaskRoomTx(ctx context.Context, tx *sql.Tx, spaceID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "space-tasks:"+spaceID); err != nil {
		return err
	}
	var ownerID string
	if err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM spaces WHERE id=$1`, spaceID).Scan(&ownerID); err != nil {
		return err
	}
	limits, _, err := accountControlsTx(ctx, tx, ownerID)
	if err != nil || limits.TasksPerSpace == nil {
		return err
	}
	var count int64
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_tasks WHERE space_id=$1 AND archived_at IS NULL`, spaceID).Scan(&count); err != nil {
		return err
	}
	if count >= *limits.TasksPerSpace {
		return ErrSpaceTaskLimit
	}
	return nil
}

func normalizeTaskTitle(title string) (string, error) {
	title = strings.Join(strings.Fields(title), " ")
	if title == "" || utf8.RuneCountInString(title) > 240 {
		return "", ErrSpaceInvalid
	}
	return title, nil
}

func taskRankAfterTx(ctx context.Context, tx *sql.Tx, teamID, status, afterID, selfID string) (string, error) {
	var low, high string
	if afterID == "" {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(min(rank),'') FROM space_tasks WHERE team_id=$1 AND status=$2 AND id<>$3 AND archived_at IS NULL`,
			teamID, status, selfID).Scan(&high)
		if err != nil {
			return "", err
		}
	} else {
		err := tx.QueryRowContext(ctx, `SELECT rank FROM space_tasks WHERE team_id=$1 AND id=$2`, teamID, afterID).Scan(&low)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrSpaceInvalid
		}
		if err != nil {
			return "", err
		}
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(min(rank),'') FROM space_tasks WHERE team_id=$1 AND status=$2 AND id<>$3 AND rank>$4 AND archived_at IS NULL`,
			teamID, status, selfID, low).Scan(&high)
		if err != nil {
			return "", err
		}
	}
	rank := taskRankBetween(low, high)
	if rank == "" {
		return "", ErrSpaceConflict
	}
	return rank, nil
}

func taskRankLastTx(ctx context.Context, tx *sql.Tx, teamID, status string) (string, error) {
	var last string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(rank),'') FROM space_tasks WHERE team_id=$1 AND status=$2 AND archived_at IS NULL`,
		teamID, status).Scan(&last); err != nil {
		return "", err
	}
	rank := taskRankBetween(last, "")
	if rank == "" {
		return "", ErrSpaceConflict
	}
	return rank, nil
}

func (db *Database) CreateSpaceTask(ctx context.Context, userID, spaceID string, input SpaceTaskInput) (*SpaceTask, error) {
	if input.TeamID == nil || input.Title == nil {
		return nil, ErrSpaceInvalid
	}
	title, err := normalizeTaskTitle(*input.Title)
	if err != nil {
		return nil, err
	}
	status := "todo"
	if input.Status != nil {
		status = *input.Status
	}
	if !taskStatuses[status] {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceTask
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireTeamVisibleTx(ctx, tx, userID, *input.TeamID); err != nil {
			return err
		}
		if err := requireSpaceTaskRoomTx(ctx, tx, spaceID); err != nil {
			return err
		}
		if status, err = landingStatusTx(ctx, tx, *input.TeamID, userID, status); err != nil {
			return err
		}
		if status == "triage" {
			input.ColumnID = nil
		}
		var number int64
		err = tx.QueryRowContext(ctx, `UPDATE space_teams SET next_number=next_number+1 WHERE space_id=$1 AND id=$2 AND archived_at IS NULL
			RETURNING next_number-1`, spaceID, *input.TeamID).Scan(&number)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		rank, err := taskRankLastTx(ctx, tx, *input.TeamID, status)
		if err != nil {
			return err
		}
		id := "space_task_" + uuid.NewString()
		var completed *time.Time
		if taskClosed(status) {
			now := time.Now()
			completed = &now
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_tasks(id,space_id,team_id,number,title,status,rank,created_by_user_id,completed_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, id, spaceID, *input.TeamID, number, title, status, rank, userID, completed); err != nil {
			return err
		}
		if err := subscribeTx(ctx, tx, spaceID, id, userID); err != nil {
			return err
		}
		teamID := *input.TeamID
		input.Title, input.Status, input.TeamID = nil, nil, nil
		if err := applySpaceTaskInputTx(ctx, tx, spaceID, id, userID, input, false); err != nil {
			return err
		}
		if input.CycleID == nil {
			if err := joinCycleTx(ctx, tx, id, teamID, func(string, map[string]any) error { return nil }); err != nil {
				return err
			}
		}
		if err := fillRequiredFieldsTx(ctx, tx, teamID, []string{id}); err != nil {
			return err
		}
		if err := recordTaskActivityTx(ctx, tx, spaceID, id, userID, "created", nil); err != nil {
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

func (db *Database) UpdateSpaceTask(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskInput) (*SpaceTask, error) {
	var out *SpaceTask
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var revision int64
		var creator string
		err = tx.QueryRowContext(ctx, `SELECT revision,COALESCE(created_by_user_id,'') FROM space_tasks WHERE space_id=$1 AND id=$2 FOR UPDATE`,
			spaceID, taskID).Scan(&revision, &creator)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if input.Revision != 0 && input.Revision != revision {
			return ErrSpaceConflict
		}
		if input.Archived != nil && !canManageTaskContent(access, creator, userID) {
			return ErrSpaceForbidden
		}
		if err := applySpaceTaskInputTx(ctx, tx, spaceID, taskID, userID, input, true); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET revision=revision+1,updated_at=now() WHERE id=$1`, taskID); err != nil {
			return err
		}
		if out, err = spaceTaskTx(ctx, tx, access, userID, spaceID, taskID); err != nil {
			return err
		}
		return recordTaskEventTx(ctx, tx, spaceID, userID, "task.updated", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceTask(ctx context.Context, userID, spaceID, taskID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var creator, teamID string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by_user_id,''),team_id FROM space_tasks WHERE space_id=$1 AND id=$2 FOR UPDATE`,
			spaceID, taskID).Scan(&creator, &teamID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if !canManageTaskContent(access, creator, userID) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_tasks WHERE id=$1`, taskID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "task.removed", taskID, map[string]any{"task_id": taskID, "team_id": teamID})
		return err
	})
}
