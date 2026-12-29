package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"
)

const maxCommentReactions = 100

// threadTopTx finds the comment that a reply goes under, which is never a reply itself.
func threadTopTx(ctx context.Context, tx *sql.Tx, taskID, parentID string) (string, error) {
	if parentID = strings.TrimSpace(parentID); parentID == "" {
		return "", nil
	}
	var top string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(parent_id,id) FROM space_task_comments WHERE id=$1 AND task_id=$2`, parentID, taskID).Scan(&top)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSpaceInvalid
	}
	return top, err
}

// tellOfCommentTx tells those whom a comment names, and then everyone else who hears of the task.
func tellOfCommentTx(ctx context.Context, tx *sql.Tx, spaceID string, comment *SpaceTaskComment) error {
	if err := subscribeTx(ctx, tx, spaceID, comment.TaskID, comment.AuthorUserID); err != nil {
		return err
	}
	data := map[string]any{"comment_id": comment.ID, "body": excerpt(comment.Body)}
	if comment.ParentID != "" {
		data["reply"] = true
	}
	named, err := tellMentionedTx(ctx, tx, spaceID, comment.TaskID, comment.AuthorUserID, comment.Body, data)
	if err != nil {
		return err
	}
	return tellSubscribersTx(ctx, tx, spaceID, comment.TaskID, comment.AuthorUserID, "comment", data, named)
}

// UpdateSpaceTaskComment changes what a comment says, which only its author may, or resolves its thread, which anyone
// who sees the task may.
func (db *Database) UpdateSpaceTaskComment(ctx context.Context, userID, spaceID, commentID string, input SpaceTaskCommentInput) (*SpaceTaskComment, error) {
	body := ""
	if input.Body != "" || input.Resolved == nil {
		var err error
		if body, err = normalizeTaskComment(input.Body); err != nil {
			return nil, err
		}
	}
	actor := BotActorFromContext(ctx)
	isAgentRun := actor.BotID != "" || actor.RunID != ""
	if isAgentRun && input.Resolved != nil {
		return nil, ErrSpaceForbidden
	}
	return db.changeTaskComment(ctx, userID, spaceID, commentID, func(tx *sql.Tx, comment *SpaceTaskComment) error {
		if body != "" {
			chatRuns, err := chatRunsTx(ctx, tx)
			if err != nil {
				return err
			}
			if !canEditTaskCommentForActor(comment, userID, actor, chatRuns...) {
				if isAgentRun {
					return ErrSpaceForbidden
				}
				return ErrSpaceNotFound
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_task_comments SET body=$2,edited_at=now() WHERE id=$1`, commentID, body); err != nil {
				return err
			}
		}
		if input.Resolved == nil {
			return nil
		}
		if comment.ParentID != "" {
			return ErrSpaceInvalid
		}
		_, err := tx.ExecContext(ctx, `UPDATE space_task_comments SET resolved_at=CASE WHEN $2 THEN COALESCE(resolved_at,now()) END,
			resolved_by_user_id=CASE WHEN $2 THEN COALESCE(resolved_by_user_id,$3) END WHERE id=$1`, commentID, *input.Resolved, userID)
		return err
	})
}

func (db *Database) ReactToSpaceTaskComment(ctx context.Context, userID, spaceID, commentID string, input SpaceTaskReactionInput) (*SpaceTaskComment, error) {
	emoji := strings.TrimSpace(input.Emoji)
	if emoji == "" || utf8.RuneCountInString(emoji) > 16 {
		return nil, ErrSpaceInvalid
	}
	return db.changeTaskComment(ctx, userID, spaceID, commentID, func(tx *sql.Tx, comment *SpaceTaskComment) error {
		if !input.On {
			_, err := tx.ExecContext(ctx, `DELETE FROM space_task_comment_reactions WHERE comment_id=$1 AND user_id=$2 AND emoji=$3`, commentID, userID, emoji)
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO space_task_comment_reactions(comment_id,user_id,space_id,emoji)
			SELECT $1,$2,$3,$4 WHERE (SELECT count(*) FROM space_task_comment_reactions WHERE comment_id=$1)<$5 ON CONFLICT DO NOTHING`,
			commentID, userID, spaceID, emoji, maxCommentReactions)
		if err != nil {
			return err
		}
		if added, _ := res.RowsAffected(); added == 0 || comment.AuthorUserID == "" {
			return nil
		}
		return tellTaskInboxTx(ctx, tx, spaceID, comment.TaskID, userID, "reaction", map[string]any{"emoji": emoji, "comment_id": commentID, "body": excerpt(comment.Body)},
			[]string{comment.AuthorUserID})
	})
}

func (db *Database) changeTaskComment(ctx context.Context, userID, spaceID, commentID string,
	change func(tx *sql.Tx, comment *SpaceTaskComment) error) (*SpaceTaskComment, error) {
	out := &SpaceTaskComment{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireTeamContentMemberTx(ctx, tx, userID, spaceID, "comment", commentID); err != nil {
			return err
		}
		read := func(lock string) error {
			*out = SpaceTaskComment{}
			err := scanTaskComment(tx.QueryRowContext(ctx, `SELECT `+taskCommentColumns+` FROM space_task_comments WHERE space_id=$1 AND id=$2`+lock, spaceID, commentID), out)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if err := read(` FOR UPDATE`); err != nil {
			return err
		}
		if err := change(tx, out); err != nil {
			return err
		}
		if err := read(``); err != nil {
			return err
		}
		chatRuns, err := chatRunsTx(ctx, tx)
		if err != nil {
			return err
		}
		out.CanEdit = canEditTaskCommentForActor(out, userID, BotActorFromContext(ctx), chatRuns...)
		return commentEventTx(ctx, tx, spaceID, userID, "task_comment.updated", out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
