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
	ProjectID       *string            `json:"project_id"`
	Title           *string            `json:"title"`
	Description     *string            `json:"description"`
	Status          *string            `json:"status"`
	Priority        *string            `json:"priority"`
	AssigneeUserID  *string            `json:"assignee_user_id"`
	AssigneeAgentID *string            `json:"assignee_agent_id"`
	AgentThreadID   *string            `json:"agent_thread_id"`
	ColumnID        *string            `json:"column_id"`
	Recurrence      *json.RawMessage   `json:"recurrence"`
	Fields          *map[string]string `json:"fields"`
	StartOn         *string            `json:"start_on"`
	DueOn           *string            `json:"due_on"`
	ParentTaskID    *string            `json:"parent_task_id"`
	LabelIDs        *[]string          `json:"label_ids"`
	After           *string            `json:"after"`
	Archived        *bool              `json:"archived"`
	AsAgent         string             `json:"as_agent"`
	Revision        int64              `json:"revision"`
}

var ErrSpaceTaskLimit = errors.New("space task limit reached")

type taskActor struct {
	userID  string
	agentID string
}

func taskActorFor(ctx context.Context, tx *sql.Tx, userID, spaceID, asAgent string) (taskActor, error) {
	actor := taskActor{userID: userID}
	asAgent = strings.TrimSpace(asAgent)
	if asAgent == "" {
		return actor, nil
	}
	visible, err := agentVisibleTx(ctx, tx, userID, spaceID, asAgent)
	if err != nil {
		return actor, err
	}
	if !visible {
		return actor, ErrSpaceInvalid
	}
	actor.agentID = asAgent
	return actor, nil
}

func recordTaskActivityTx(ctx context.Context, tx *sql.Tx, spaceID, taskID string, actor taskActor, kind string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO space_task_activity(space_id,task_id,actor_user_id,actor_agent_id,kind,data)
		VALUES($1,$2,NULLIF($3,''),$4,$5,$6)`, spaceID, taskID, actor.userID, actor.agentID, kind, raw)
	return err
}

func recordTaskEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, event string, task *SpaceTask) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, event, task.ID, map[string]any{
		"task_id": task.ID, "project_id": task.ProjectID, "revision": task.Revision, "task": task,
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

func taskRankAfterTx(ctx context.Context, tx *sql.Tx, projectID, status, afterID, selfID string) (string, error) {
	var low, high string
	if afterID == "" {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(min(rank),'') FROM space_tasks WHERE project_id=$1 AND status=$2 AND id<>$3 AND archived_at IS NULL`,
			projectID, status, selfID).Scan(&high)
		if err != nil {
			return "", err
		}
	} else {
		err := tx.QueryRowContext(ctx, `SELECT rank FROM space_tasks WHERE project_id=$1 AND id=$2`, projectID, afterID).Scan(&low)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrSpaceInvalid
		}
		if err != nil {
			return "", err
		}
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(min(rank),'') FROM space_tasks WHERE project_id=$1 AND status=$2 AND id<>$3 AND rank>$4 AND archived_at IS NULL`,
			projectID, status, selfID, low).Scan(&high)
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

func taskRankLastTx(ctx context.Context, tx *sql.Tx, projectID, status string) (string, error) {
	var last string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(rank),'') FROM space_tasks WHERE project_id=$1 AND status=$2 AND archived_at IS NULL`,
		projectID, status).Scan(&last); err != nil {
		return "", err
	}
	rank := taskRankBetween(last, "")
	if rank == "" {
		return "", ErrSpaceConflict
	}
	return rank, nil
}

func (db *Database) CreateSpaceTask(ctx context.Context, userID, spaceID string, input SpaceTaskInput) (*SpaceTask, error) {
	if input.ProjectID == nil || input.Title == nil {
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
		actor, err := taskActorFor(ctx, tx, userID, spaceID, input.AsAgent)
		if err != nil {
			return err
		}
		if err := requireProjectVisibleTx(ctx, tx, access, userID, *input.ProjectID); err != nil {
			return err
		}
		if err := requireSpaceTaskRoomTx(ctx, tx, spaceID); err != nil {
			return err
		}
		var number int64
		err = tx.QueryRowContext(ctx, `UPDATE space_projects SET next_number=next_number+1 WHERE space_id=$1 AND id=$2 AND archived_at IS NULL
			RETURNING next_number-1`, spaceID, *input.ProjectID).Scan(&number)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		rank, err := taskRankLastTx(ctx, tx, *input.ProjectID, status)
		if err != nil {
			return err
		}
		id := "space_task_" + uuid.NewString()
		var completed *time.Time
		if taskClosed(status) {
			now := time.Now()
			completed = &now
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_tasks(id,space_id,project_id,number,title,status,rank,created_by_user_id,created_by_agent_id,completed_at)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, id, spaceID, *input.ProjectID, number, title, status, rank, userID, actor.agentID, completed); err != nil {
			return err
		}
		projectID := *input.ProjectID
		input.Title, input.Status, input.ProjectID = nil, nil, nil
		if err := applySpaceTaskInputTx(ctx, tx, spaceID, id, actor, input, false); err != nil {
			return err
		}
		if err := fillRequiredFieldsTx(ctx, tx, projectID, []string{id}); err != nil {
			return err
		}
		if err := recordTaskActivityTx(ctx, tx, spaceID, id, actor, "created", nil); err != nil {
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
		if err := requireProjectContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		actor, err := taskActorFor(ctx, tx, userID, spaceID, input.AsAgent)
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
		if err := applySpaceTaskInputTx(ctx, tx, spaceID, taskID, actor, input, true); err != nil {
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
		if err := requireProjectContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var creator, projectID string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by_user_id,''),project_id FROM space_tasks WHERE space_id=$1 AND id=$2 FOR UPDATE`,
			spaceID, taskID).Scan(&creator, &projectID)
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
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "task.removed", taskID, map[string]any{"task_id": taskID, "project_id": projectID})
		return err
	})
}
