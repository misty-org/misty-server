package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// CreateArtifactComment creates a new anchored comment thread on an artifact and notifies @mentioned collaborators.
func (db *Database) CreateArtifactComment(ctx context.Context, userID, spaceID, artifactID string, input ArtifactCommentCreateInput) (*ArtifactCommentThread, *ArtifactCommentMentionResult, error) {
	body, err := normalizeArtifactCommentBody(input.Body)
	if err != nil {
		return nil, nil, err
	}
	anchor, err := normalizeArtifactCommentAnchor(input.Anchor)
	if err != nil {
		return nil, nil, err
	}
	var thread *ArtifactCommentThread
	var mention *ArtifactCommentMentionResult
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false)
		if err != nil {
			return err
		}
		if artifact.Trashed() {
			return ErrArtifactTrashed
		}
		artifactType, err := normalizeArtifactCommentType(input.ArtifactType, artifact)
		if err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_artifact_comments WHERE artifact_id=$1 AND deleted_at IS NULL`, artifact.ID).Scan(&count); err != nil {
			return err
		}
		if count >= maxArtifactCommentsPerArtifact {
			return ErrSpaceLimit
		}
		mentions, err := resolveCommentMentionsTx(ctx, tx, spaceID, artifact.ID, userID, body, input.Mentions)
		if err != nil {
			return err
		}
		actor := BotActorFromContext(ctx)
		id := "art_cmt_" + uuid.NewString()
		out := &ArtifactCommentThread{Replies: []ArtifactCommentReply{}}
		var anchorBytes []byte
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_artifact_comments(
				id, space_id, artifact_id, artifact_type, anchor, author_user_id, actor_bot_id, actor_run_id, body, mentions, status
			) VALUES($1,$2,$3,$4,$5::jsonb,$6,$7,$8,$9,$10,'open')
			RETURNING id, space_id, artifact_id, artifact_type, anchor, COALESCE(author_user_id,''),
				body, COALESCE(mentions,'{}'::text[]), status, COALESCE(resolved_by,''), resolved_at, created_at, updated_at, actor_bot_id, actor_run_id`,
			id, spaceID, artifact.ID, artifactType, string(anchor), userID, actor.BotID, actor.RunID, body, pq.Array(mentions)).Scan(
			&out.ID, &out.SpaceID, &out.ArtifactID, &out.ArtifactType, &anchorBytes, &out.AuthorUserID,
			&out.Body, pq.Array(&out.Mentions), &out.Status, &out.ResolvedBy, &out.ResolvedAt,
			&out.CreatedAt, &out.UpdatedAt, &out.ActorBotID, &out.ActorRunID,
		); err != nil {
			return err
		}
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(&out.AuthorName)
		out.ArtifactName = artifact.Name
		out.Anchor = json.RawMessage(anchorBytes)
		if out.Mentions == nil {
			out.Mentions = []string{}
		}
		out.CanDelete = canDeleteArtifactComment(out.AuthorUserID, userID, access, runAccessFrom(ctx) != nil)
		thread = out
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "artifact.comment.created", artifact.ID, map[string]any{
			"artifact_id": artifact.ID,
			"thread_id":   out.ID,
			"thread":      out,
		}); err != nil {
			return err
		}
		mention, err = recordCommentMentionsTx(ctx, tx, spaceID, artifact, out.ID, "", userID, "artifact", body, mentions)
		return err
	})
	return thread, mention, err
}

// ReplyArtifactComment appends a reply to an existing artifact comment thread.
func (db *Database) ReplyArtifactComment(ctx context.Context, userID, spaceID, threadID string, input ArtifactCommentReplyInput) (*ArtifactCommentReply, *ArtifactCommentMentionResult, error) {
	body, err := normalizeArtifactCommentBody(input.Body)
	if err != nil {
		return nil, nil, err
	}
	var reply *ArtifactCommentReply
	var mention *ArtifactCommentMentionResult
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var artifactID string
		err = tx.QueryRowContext(ctx, `SELECT artifact_id FROM space_artifact_comments WHERE space_id=$1 AND id=$2 AND deleted_at IS NULL FOR UPDATE`,
			spaceID, threadID).Scan(&artifactID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false)
		if err != nil {
			return err
		}
		if artifact.Trashed() {
			return ErrArtifactTrashed
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_artifact_comment_replies WHERE thread_id=$1 AND deleted_at IS NULL`, threadID).Scan(&count); err != nil {
			return err
		}
		if count >= maxArtifactRepliesPerThread {
			return ErrSpaceLimit
		}
		mentions, err := resolveCommentMentionsTx(ctx, tx, spaceID, artifact.ID, userID, body, input.Mentions)
		if err != nil {
			return err
		}
		actor := BotActorFromContext(ctx)
		id := "art_rpl_" + uuid.NewString()
		out := &ArtifactCommentReply{}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_artifact_comment_replies(
				id, thread_id, space_id, artifact_id, author_user_id, actor_bot_id, actor_run_id, body, mentions
			) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)
			RETURNING id, thread_id, space_id, artifact_id, COALESCE(author_user_id,''),
				body, COALESCE(mentions,'{}'::text[]), created_at, updated_at, actor_bot_id, actor_run_id`,
			id, threadID, spaceID, artifact.ID, userID, actor.BotID, actor.RunID, body, pq.Array(mentions)).Scan(
			&out.ID, &out.ThreadID, &out.SpaceID, &out.ArtifactID, &out.AuthorUserID,
			&out.Body, pq.Array(&out.Mentions), &out.CreatedAt, &out.UpdatedAt, &out.ActorBotID, &out.ActorRunID,
		); err != nil {
			return err
		}
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(&out.AuthorName)
		if out.Mentions == nil {
			out.Mentions = []string{}
		}
		out.CanDelete = canDeleteArtifactComment(out.AuthorUserID, userID, access, runAccessFrom(ctx) != nil)
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifact_comments SET updated_at=now() WHERE id=$1`, threadID); err != nil {
			return err
		}
		reply = out
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "artifact.comment.replied", artifact.ID, map[string]any{
			"artifact_id": artifact.ID,
			"thread_id":   threadID,
			"reply":       out,
		}); err != nil {
			return err
		}
		mention, err = recordCommentMentionsTx(ctx, tx, spaceID, artifact, threadID, out.ID, userID, "artifact", body, mentions)
		return err
	})
	return reply, mention, err
}

// SetArtifactCommentStatus resolves or reopens an artifact comment thread.
func (db *Database) SetArtifactCommentStatus(ctx context.Context, userID, spaceID, threadID, status string) (*ArtifactCommentThread, error) {
	if status != ArtifactCommentStatusOpen && status != ArtifactCommentStatusResolved {
		return nil, ErrSpaceInvalid
	}
	out := &ArtifactCommentThread{Replies: []ArtifactCommentReply{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var artifactID string
		err = tx.QueryRowContext(ctx, `SELECT artifact_id FROM space_artifact_comments WHERE space_id=$1 AND id=$2 AND deleted_at IS NULL FOR UPDATE`,
			spaceID, threadID).Scan(&artifactID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false)
		if err != nil {
			return err
		}
		if artifact.Trashed() {
			return ErrArtifactTrashed
		}
		var resolvedBy any
		var resolvedAt any
		if status == ArtifactCommentStatusResolved {
			resolvedBy = userID
			resolvedAt = time.Now().UTC()
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifact_comments
			SET status=$2, resolved_by=$3, resolved_at=$4, updated_at=now()
			WHERE id=$1`, threadID, status, resolvedBy, resolvedAt); err != nil {
			return err
		}
		var anchorBytes []byte
		if err := tx.QueryRowContext(ctx, `SELECT c.id, c.space_id, c.artifact_id, c.artifact_type, c.anchor,
				COALESCE(c.author_user_id,''), COALESCE(au.username,''),
				c.body, COALESCE(c.mentions,'{}'::text[]), c.status,
				COALESCE(c.resolved_by,''), COALESCE(ru.username,''),
				c.resolved_at, c.created_at, c.updated_at, c.actor_bot_id, c.actor_run_id
			FROM space_artifact_comments c
			LEFT JOIN users au ON au.id = c.author_user_id
			LEFT JOIN users ru ON ru.id = c.resolved_by
			WHERE c.id = $1`, threadID).Scan(
			&out.ID, &out.SpaceID, &out.ArtifactID, &out.ArtifactType, &anchorBytes,
			&out.AuthorUserID, &out.AuthorName,
			&out.Body, pq.Array(&out.Mentions), &out.Status,
			&out.ResolvedBy, &out.ResolvedByName,
			&out.ResolvedAt, &out.CreatedAt, &out.UpdatedAt, &out.ActorBotID, &out.ActorRunID,
		); err != nil {
			return err
		}
		isAgent := runAccessFrom(ctx) != nil
		out.ArtifactName = artifact.Name
		out.Anchor = json.RawMessage(anchorBytes)
		if out.Mentions == nil {
			out.Mentions = []string{}
		}
		out.CanDelete = canDeleteArtifactComment(out.AuthorUserID, userID, access, isAgent)
		repliesByThread, err := loadRepliesForThreadsTx(ctx, tx, []string{out.ID}, userID, access, isAgent)
		if err != nil {
			return err
		}
		if replies := repliesByThread[out.ID]; len(replies) > 0 {
			out.Replies = replies
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "artifact.comment.updated", artifact.ID, map[string]any{
			"artifact_id": artifact.ID,
			"thread_id":   out.ID,
			"status":      out.Status,
			"thread":      out,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteArtifactComment soft-deletes a comment thread (author or Space admin/owner only).
func (db *Database) DeleteArtifactComment(ctx context.Context, userID, spaceID, threadID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var artifactID, authorID string
		err = tx.QueryRowContext(ctx, `SELECT artifact_id, COALESCE(author_user_id,'')
			FROM space_artifact_comments
			WHERE space_id=$1 AND id=$2 AND deleted_at IS NULL FOR UPDATE`, spaceID, threadID).Scan(&artifactID, &authorID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if _, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false); err != nil {
			return err
		}
		if !canDeleteArtifactComment(authorID, userID, access, runAccessFrom(ctx) != nil) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifact_comments SET deleted_at=now(), updated_at=now() WHERE id=$1`, threadID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "artifact.comment.deleted", artifactID, map[string]any{
			"artifact_id": artifactID,
			"thread_id":   threadID,
		})
		return err
	})
}
