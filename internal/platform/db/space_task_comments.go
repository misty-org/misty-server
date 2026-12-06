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

type SpaceTaskComment struct {
	ID            string     `json:"id"`
	TaskID        string     `json:"task_id"`
	AuthorUserID  string     `json:"author_user_id,omitempty"`
	AuthorAgentID string     `json:"author_agent_id,omitempty"`
	Body          string     `json:"body"`
	CanEdit       bool       `json:"can_edit"`
	EditedAt      *time.Time `json:"edited_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

type SpaceTaskActivity struct {
	ID          int64           `json:"id"`
	ActorUserID string          `json:"actor_user_id,omitempty"`
	ActorAgent  string          `json:"actor_agent_id,omitempty"`
	Kind        string          `json:"kind"`
	Data        json.RawMessage `json:"data"`
	CreatedAt   time.Time       `json:"created_at"`
}

type SpaceTaskCommentInput struct {
	Body    string `json:"body"`
	AsAgent string `json:"as_agent"`
}

const maxTaskComments = 1000
const maxTaskActivity = 500

func normalizeTaskComment(body string) (string, error) {
	body = strings.TrimSpace(body)
	if body == "" || utf8.RuneCountInString(body) > 10000 {
		return "", ErrSpaceInvalid
	}
	return body, nil
}

func scanTaskComment(row interface{ Scan(...any) error }, out *SpaceTaskComment) error {
	return row.Scan(&out.ID, &out.TaskID, &out.AuthorUserID, &out.AuthorAgentID, &out.Body, &out.EditedAt, &out.CreatedAt)
}

const taskCommentColumns = `id,task_id,COALESCE(author_user_id,''),author_agent_id,body,edited_at,created_at`

func canEditTaskComment(comment *SpaceTaskComment, userID string) bool {
	return comment.AuthorUserID == userID
}

func spaceTaskCommentsTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, taskID string) ([]SpaceTaskComment, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+taskCommentColumns+` FROM space_task_comments WHERE task_id=$1 ORDER BY created_at,id LIMIT $2`,
		taskID, maxTaskComments)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SpaceTaskComment{}
	for rows.Next() {
		var item SpaceTaskComment
		if err := scanTaskComment(rows, &item); err != nil {
			return nil, err
		}
		item.CanEdit = canEditTaskComment(&item, userID)
		items = append(items, item)
	}
	return items, rows.Err()
}

func spaceTaskActivityTx(ctx context.Context, tx *sql.Tx, taskID string) ([]SpaceTaskActivity, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,COALESCE(actor_user_id,''),actor_agent_id,kind,data,created_at FROM (
		SELECT * FROM space_task_activity WHERE task_id=$1 ORDER BY id DESC LIMIT $2) a ORDER BY id`, taskID, maxTaskActivity)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SpaceTaskActivity{}
	for rows.Next() {
		var item SpaceTaskActivity
		var data []byte
		if err := rows.Scan(&item.ID, &item.ActorUserID, &item.ActorAgent, &item.Kind, &data, &item.CreatedAt); err != nil {
			return nil, err
		}
		item.Data = json.RawMessage(data)
		items = append(items, item)
	}
	return items, rows.Err()
}

func commentEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, event string, comment *SpaceTaskComment) error {
	var projectID string
	if err := tx.QueryRowContext(ctx, `SELECT project_id FROM space_tasks WHERE id=$1`, comment.TaskID).Scan(&projectID); err != nil {
		return err
	}
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, event, comment.ID, map[string]any{
		"task_id": comment.TaskID, "project_id": projectID, "comment_id": comment.ID, "comment": comment,
	})
	return err
}

func (db *Database) CreateSpaceTaskComment(ctx context.Context, userID, spaceID, taskID string, input SpaceTaskCommentInput) (*SpaceTaskComment, error) {
	body, err := normalizeTaskComment(input.Body)
	if err != nil {
		return nil, err
	}
	out := &SpaceTaskComment{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireProjectContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		actor, err := taskActorFor(ctx, tx, userID, spaceID, input.AsAgent)
		if err != nil {
			return err
		}
		var count int
		err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM space_task_comments WHERE task_id=t.id) FROM space_tasks t WHERE t.space_id=$1 AND t.id=$2 FOR UPDATE`,
			spaceID, taskID).Scan(&count)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if count >= maxTaskComments {
			return ErrSpaceLimit
		}
		id := "space_task_comment_" + uuid.NewString()
		if err := scanTaskComment(tx.QueryRowContext(ctx, `INSERT INTO space_task_comments(id,space_id,task_id,author_user_id,author_agent_id,body)
			VALUES($1,$2,$3,$4,$5,$6) RETURNING `+taskCommentColumns, id, spaceID, taskID, userID, actor.agentID, body), out); err != nil {
			return err
		}
		out.CanEdit = canEditTaskComment(out, userID)
		if _, err := tx.ExecContext(ctx, `UPDATE space_tasks SET updated_at=now() WHERE id=$1`, taskID); err != nil {
			return err
		}
		return commentEventTx(ctx, tx, spaceID, userID, "task_comment.created", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) UpdateSpaceTaskComment(ctx context.Context, userID, spaceID, commentID string, input SpaceTaskCommentInput) (*SpaceTaskComment, error) {
	body, err := normalizeTaskComment(input.Body)
	if err != nil {
		return nil, err
	}
	out := &SpaceTaskComment{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireProjectContentMemberTx(ctx, tx, userID, spaceID, "comment", commentID); err != nil {
			return err
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		err := scanTaskComment(tx.QueryRowContext(ctx, `UPDATE space_task_comments SET body=$4,edited_at=now()
			WHERE space_id=$1 AND id=$2 AND author_user_id=$3 RETURNING `+taskCommentColumns, spaceID, commentID, userID, body), out)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		out.CanEdit = true
		return commentEventTx(ctx, tx, spaceID, userID, "task_comment.updated", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteSpaceTaskComment(ctx context.Context, userID, spaceID, commentID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireProjectContentMemberTx(ctx, tx, userID, spaceID, "comment", commentID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		comment := &SpaceTaskComment{}
		err = scanTaskComment(tx.QueryRowContext(ctx, `SELECT `+taskCommentColumns+` FROM space_task_comments WHERE space_id=$1 AND id=$2 FOR UPDATE`,
			spaceID, commentID), comment)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if comment.AuthorUserID != userID && !access.owner && !access.base.Has(PermissionTasksManage) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_task_comments WHERE id=$1`, commentID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "task_comment.removed", commentID, map[string]any{
			"task_id": comment.TaskID, "comment_id": commentID,
		})
		return err
	})
}
