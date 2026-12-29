package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type SpaceTaskComment struct {
	ID           string     `json:"id"`
	TaskID       string     `json:"task_id"`
	AuthorUserID string     `json:"author_user_id,omitempty"`
	Body         string     `json:"body"`
	CanEdit      bool       `json:"can_edit"`
	EditedAt     *time.Time `json:"edited_at,omitempty"`
	// ParentID is the comment that a reply answers. Replies are never answered themselves.
	ParentID         string                 `json:"parent_id,omitempty"`
	ResolvedAt       *time.Time             `json:"resolved_at,omitempty"`
	ResolvedByUserID string                 `json:"resolved_by_user_id,omitempty"`
	Reactions        []TaskCommentReactions `json:"reactions"`
	CreatedAt        time.Time              `json:"created_at"`
	// ActorBotID and ActorRunID record which agent or Bot authored this comment, for server-side
	// own-comment edit enforcement. Never serialized to JSON so teammates never see agent metadata.
	ActorBotID string `json:"-"`
	ActorRunID string `json:"-"`
}

// TaskCommentReactions is who answered a comment with one emoji.
type TaskCommentReactions struct {
	Emoji   string   `json:"emoji"`
	UserIDs []string `json:"user_ids"`
}

type SpaceTaskActivity struct {
	ID          int64           `json:"id"`
	ActorUserID string          `json:"actor_user_id,omitempty"`
	ActorBotID  string          `json:"actor_bot_id,omitempty"`
	ActorRunID  string          `json:"actor_run_id,omitempty"`
	Kind        string          `json:"kind"`
	Data        json.RawMessage `json:"data"`
	CreatedAt   time.Time       `json:"created_at"`
}

type SpaceTaskCommentInput struct {
	Body     string `json:"body"`
	ParentID string `json:"parent_id"`
	Resolved *bool  `json:"resolved"`
}

type SpaceTaskReactionInput struct {
	Emoji string `json:"emoji"`
	On    bool   `json:"on"`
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
	var reactions []byte
	if err := row.Scan(&out.ID, &out.TaskID, &out.AuthorUserID, &out.Body, &out.EditedAt, &out.CreatedAt, &out.ParentID, &out.ResolvedAt,
		&out.ResolvedByUserID, &reactions, &out.ActorBotID, &out.ActorRunID); err != nil {
		return err
	}
	return json.Unmarshal(reactions, &out.Reactions)
}

const taskCommentColumns = `id,task_id,COALESCE(author_user_id,''),body,edited_at,created_at,
	COALESCE(parent_id,''),resolved_at,COALESCE(resolved_by_user_id,''),
	COALESCE((SELECT json_agg(json_build_object('emoji',r.emoji,'user_ids',r.users) ORDER BY r.first,r.emoji) FROM (
		SELECT emoji,min(created_at) AS first,json_agg(user_id ORDER BY created_at,user_id) AS users
		FROM space_task_comment_reactions WHERE comment_id=space_task_comments.id GROUP BY emoji) r),'[]'),
	COALESCE(actor_bot_id,''),COALESCE(actor_run_id,'')`

func canEditTaskComment(comment *SpaceTaskComment, userID string) bool {
	return comment != nil && comment.AuthorUserID == userID
}

// canEditTaskCommentForActor enforces that a run pass may ONLY edit a comment authored by that
// exact Bot or run — never a human's comment (even its own owner's) and never another agent's. Each
// turn of a chat is a run of its own, so chatRuns are the other runs of the same chat and family.
func canEditTaskCommentForActor(comment *SpaceTaskComment, userID string, actor BotActor, chatRuns ...string) bool {
	if !canEditTaskComment(comment, userID) {
		return false
	}
	if actor.BotID == "" && actor.RunID == "" {
		return true
	}
	if actor.BotID != "" {
		return comment.ActorBotID == actor.BotID
	}
	return comment.ActorBotID == "" && comment.ActorRunID != "" &&
		(comment.ActorRunID == actor.RunID || slices.Contains(chatRuns, comment.ActorRunID))
}

// chatRunsTx are the runs that belong to the same chat or the same family as the asking one. It is empty for people.
func chatRunsTx(ctx context.Context, tx *sql.Tx) ([]string, error) {
	access := runAccessFrom(ctx)
	if access == nil || access.run.BotID != "" {
		return nil, nil
	}
	return idsTx(ctx, tx, `SELECT id FROM owner_runs WHERE owner_user_id=$1 AND kind='agent' AND (root_run_id=$2 OR (session_id<>'' AND session_id=$3))`,
		access.run.OwnerUserID, access.run.RootRunID, access.run.SessionID)
}

func spaceTaskCommentsTx(ctx context.Context, tx *sql.Tx, access *memberAccess, userID, taskID string) ([]SpaceTaskComment, error) {
	chatRuns, err := chatRunsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+taskCommentColumns+` FROM space_task_comments WHERE task_id=$1 ORDER BY created_at,id LIMIT $2`,
		taskID, maxTaskComments)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	actor := BotActorFromContext(ctx)
	items := []SpaceTaskComment{}
	for rows.Next() {
		var item SpaceTaskComment
		if err := scanTaskComment(rows, &item); err != nil {
			return nil, err
		}
		item.CanEdit = canEditTaskCommentForActor(&item, userID, actor, chatRuns...)
		items = append(items, item)
	}
	return items, rows.Err()
}

func spaceTaskActivityTx(ctx context.Context, tx *sql.Tx, viewerUserID, taskID string) ([]SpaceTaskActivity, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,COALESCE(actor_user_id,''),actor_bot_id,actor_run_id,kind,data,created_at FROM (
		SELECT * FROM space_task_activity WHERE task_id=$1 ORDER BY id DESC LIMIT $2) a ORDER BY id`, taskID, maxTaskActivity)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SpaceTaskActivity{}
	for rows.Next() {
		var item SpaceTaskActivity
		var data []byte
		if err := rows.Scan(&item.ID, &item.ActorUserID, &item.ActorBotID, &item.ActorRunID, &item.Kind, &data, &item.CreatedAt); err != nil {
			return nil, err
		}
		if item.ActorUserID == "" || item.ActorUserID != viewerUserID {
			item.ActorBotID = ""
			item.ActorRunID = ""
		}
		item.Data = json.RawMessage(data)
		items = append(items, item)
	}
	return items, rows.Err()
}

func commentEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, event string, comment *SpaceTaskComment) error {
	var teamID string
	if err := tx.QueryRowContext(ctx, `SELECT team_id FROM space_tasks WHERE id=$1`, comment.TaskID).Scan(&teamID); err != nil {
		return err
	}
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, event, comment.ID, map[string]any{
		"task_id": comment.TaskID, "team_id": teamID, "comment_id": comment.ID, "comment": comment,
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
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "task", taskID); err != nil {
			return err
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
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
		parent, err := threadTopTx(ctx, tx, taskID, input.ParentID)
		if err != nil {
			return err
		}
		actor := BotActorFromContext(ctx)
		id := "space_task_comment_" + uuid.NewString()
		if err := scanTaskComment(tx.QueryRowContext(ctx, `INSERT INTO space_task_comments(id,space_id,task_id,author_user_id,body,parent_id,actor_bot_id,actor_run_id)
			VALUES($1,$2,$3,$4,$5,NULLIF($6,''),$7,$8) RETURNING `+taskCommentColumns, id, spaceID, taskID, userID, body, parent, actor.BotID, actor.RunID), out); err != nil {
			return err
		}
		if err := tellOfCommentTx(ctx, tx, spaceID, out); err != nil {
			return err
		}
		out.CanEdit = canEditTaskCommentForActor(out, userID, actor)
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

func (db *Database) DeleteSpaceTaskComment(ctx context.Context, userID, spaceID, commentID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "comment", commentID); err != nil {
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
