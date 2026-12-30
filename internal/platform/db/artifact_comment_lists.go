package db

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/lib/pq"
)

// ListArtifactComments lists comment threads and replies for a single artifact.
func (db *Database) ListArtifactComments(ctx context.Context, userID, spaceID, artifactID, statusFilter string) ([]ArtifactCommentThread, error) {
	status, err := normalizeArtifactCommentStatusFilter(statusFilter)
	if err != nil {
		return nil, err
	}
	threads := []ArtifactCommentThread{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false)
		if err != nil {
			return err
		}
		if err := noteRunPlacesTx(ctx, tx, spaceID, "page", []string{artifact.ID}); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT c.id, c.space_id, c.artifact_id, c.artifact_type, c.anchor,
				COALESCE(c.author_user_id,''), COALESCE(au.username,''),
				c.body, c.mentions, CASE WHEN c.resolved_at IS NULL THEN 'open' ELSE 'resolved' END,
				COALESCE(c.resolved_by_user_id,''), COALESCE(ru.username,''),
				c.resolved_at, c.created_at, c.updated_at, c.actor_bot_id, c.actor_run_id
			FROM comments c
			LEFT JOIN users au ON au.id = c.author_user_id
			LEFT JOIN users ru ON ru.id = c.resolved_by_user_id
			WHERE c.space_id = $1 AND c.artifact_id = $2 AND c.parent_id IS NULL AND c.deleted_at IS NULL
			  AND ($3 = 'all' OR (c.resolved_at IS NULL) = ($3 = 'open'))
			ORDER BY c.created_at ASC, c.id ASC
			LIMIT $4`, spaceID, artifact.ID, status, maxArtifactCommentsPerArtifact)
		if err != nil {
			return err
		}
		defer rows.Close()
		isAgent := runAccessFrom(ctx) != nil
		threadIDs := []string{}
		for rows.Next() {
			var item ArtifactCommentThread
			var anchorBytes []byte
			if err := rows.Scan(
				&item.ID, &item.SpaceID, &item.ArtifactID, &item.ArtifactType, &anchorBytes,
				&item.AuthorUserID, &item.AuthorName,
				&item.Body, pq.Array(&item.Mentions), &item.Status,
				&item.ResolvedBy, &item.ResolvedByName,
				&item.ResolvedAt, &item.CreatedAt, &item.UpdatedAt, &item.ActorBotID, &item.ActorRunID,
			); err != nil {
				return err
			}
			item.ArtifactName = artifact.Name
			item.Anchor = json.RawMessage(anchorBytes)
			if item.Mentions == nil {
				item.Mentions = []string{}
			}
			item.CanDelete = canDeleteArtifactComment(item.AuthorUserID, userID, access, isAgent)
			item.Replies = []ArtifactCommentReply{}
			threadIDs = append(threadIDs, item.ID)
			threads = append(threads, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		repliesByThread, err := loadRepliesForThreadsTx(ctx, tx, threadIDs, userID, access, isAgent)
		if err != nil {
			return err
		}
		for i := range threads {
			if replies := repliesByThread[threads[i].ID]; len(replies) > 0 {
				threads[i].Replies = replies
			}
		}
		return nil
	})
	return threads, err
}

// ListSpaceArtifactComments lists comment threads across visible artifacts in a Space.
func (db *Database) ListSpaceArtifactComments(ctx context.Context, userID, spaceID, statusFilter string, limit int) ([]ArtifactCommentThread, error) {
	status, err := normalizeArtifactCommentStatusFilter(statusFilter)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = defaultSpaceCommentLimit
	}
	if limit > maxSpaceCommentLimit {
		limit = maxSpaceCommentLimit
	}
	threads := []ArtifactCommentThread{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT c.id, c.space_id, c.artifact_id, a.name, c.artifact_type, c.anchor,
				COALESCE(c.author_user_id,''), COALESCE(au.username,''),
				c.body, c.mentions, CASE WHEN c.resolved_at IS NULL THEN 'open' ELSE 'resolved' END,
				COALESCE(c.resolved_by_user_id,''), COALESCE(ru.username,''),
				c.resolved_at, c.created_at, c.updated_at, c.actor_bot_id, c.actor_run_id
			FROM comments c
			JOIN space_artifacts a ON a.id = c.artifact_id AND a.space_id = c.space_id`+artifactAround+`
			LEFT JOIN users au ON au.id = c.author_user_id
			LEFT JOIN users ru ON ru.id = c.resolved_by_user_id
			WHERE c.space_id = $1 AND c.artifact_id IS NOT NULL AND c.parent_id IS NULL AND c.deleted_at IS NULL
			  AND a.trashed_at IS NULL AND NOT anc_info.ancestor_trashed
			  AND misty_sees_artifact(a.id, $2)
			  AND NOT anc_info.run_hidden
			  AND ($3 = 'all' OR (c.resolved_at IS NULL) = ($3 = 'open'))
			ORDER BY c.updated_at DESC, c.id DESC
			LIMIT $4`, spaceID, userID, status, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		isAgent := runAccessFrom(ctx) != nil
		threadIDs := []string{}
		artifactIDs := []string{}
		seenArtifacts := map[string]bool{}
		for rows.Next() {
			var item ArtifactCommentThread
			var anchorBytes []byte
			if err := rows.Scan(
				&item.ID, &item.SpaceID, &item.ArtifactID, &item.ArtifactName, &item.ArtifactType, &anchorBytes,
				&item.AuthorUserID, &item.AuthorName,
				&item.Body, pq.Array(&item.Mentions), &item.Status,
				&item.ResolvedBy, &item.ResolvedByName,
				&item.ResolvedAt, &item.CreatedAt, &item.UpdatedAt, &item.ActorBotID, &item.ActorRunID,
			); err != nil {
				return err
			}
			item.Anchor = json.RawMessage(anchorBytes)
			if item.Mentions == nil {
				item.Mentions = []string{}
			}
			item.CanDelete = canDeleteArtifactComment(item.AuthorUserID, userID, access, isAgent)
			item.Replies = []ArtifactCommentReply{}
			threadIDs = append(threadIDs, item.ID)
			if !seenArtifacts[item.ArtifactID] {
				seenArtifacts[item.ArtifactID] = true
				artifactIDs = append(artifactIDs, item.ArtifactID)
			}
			threads = append(threads, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := noteRunPlacesTx(ctx, tx, spaceID, "page", artifactIDs); err != nil {
			return err
		}
		repliesByThread, err := loadRepliesForThreadsTx(ctx, tx, threadIDs, userID, access, isAgent)
		if err != nil {
			return err
		}
		for i := range threads {
			if replies := repliesByThread[threads[i].ID]; len(replies) > 0 {
				threads[i].Replies = replies
			}
		}
		return nil
	})
	return threads, err
}
