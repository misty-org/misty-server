package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/accounts"
)

// RecordPageCommentMentions records @mention alerts for collaborative Page comments and broadcasts a Space event.
func (db *Database) RecordPageCommentMentions(ctx context.Context, userID, spaceID, pageID string, input PageCommentMentionInput) (*ArtifactCommentMentionResult, error) {
	body := strings.TrimSpace(input.Body)
	if body == "" && len(input.Mentions) == 0 {
		return nil, nil
	}
	if utf8.RuneCountInString(body) > maxArtifactCommentBodyRunes {
		return nil, ErrSpaceInvalid
	}
	threadID := strings.TrimSpace(input.ThreadID)
	replyID := strings.TrimSpace(input.ReplyID)
	if len(threadID) > 128 || len(replyID) > 128 {
		return nil, ErrSpaceInvalid
	}
	var mention *ArtifactCommentMentionResult
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, pageID, false)
		if err != nil {
			return err
		}
		if artifact.Trashed() {
			return ErrArtifactTrashed
		}
		mentions, err := resolveCommentMentionsTx(ctx, tx, spaceID, artifact.ID, userID, body, input.Mentions)
		if err != nil {
			return err
		}
		mention, err = recordCommentMentionsTx(ctx, tx, spaceID, artifact, threadID, replyID, userID, "page", body, mentions)
		return err
	})
	return mention, err
}

// QueueArtifactCommentMentionPush queues push notifications to the devices of collaborators @mentioned in a comment.
func (db *Database) QueueArtifactCommentMentionPush(ctx context.Context, mention *ArtifactCommentMentionResult, message PushMessage) error {
	if mention == nil || len(mention.MentionedUserIDs) == 0 {
		return nil
	}
	body, err := pushParts(message)
	if err != nil {
		return err
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `WITH due AS (
				SELECT t.id, now() + make_interval(secs => $9) AS at
				FROM session_push_targets t
				JOIN sessions s ON s.token_hash = t.session_hash AND s.user_id = t.user_id
				JOIN space_members m ON m.space_id = $6 AND m.user_id = t.user_id
				LEFT JOIN notification_settings f ON f.session_hash = t.session_hash
				WHERE t.user_id = ANY($7)
				  AND t.user_id <> $8
				  AND t.kind = ANY($5)
				  AND misty_sees_artifact($11, t.user_id)
				  AND s.expires_at > now()
				  AND s.last_used_at > now() - make_interval(secs => $10)
				  AND COALESCE(f.spaces, 'mentions') <> 'off'
				  AND NOT ($6 = ANY(COALESCE(f.muted, '{}')))
			)`+joinWaitingPush,
			message.PushCollapse(), message.PushCode(), string(body), message.PushExpiry().Seconds(), pq.Array(message.PushKinds()),
			mention.SpaceID, pq.Array(mention.MentionedUserIDs), mention.ActorUserID,
			aimedWait.Seconds(), accounts.SessionIdleTTL.Seconds(), mention.ArtifactID)
		return err
	})
}

// CommentMentionPushDigest summarizes unread artifact/page comment mentions for a push target.
func (db *Database) CommentMentionPushDigest(ctx context.Context, targetID, spaceID string) (CommentMentionPushDigest, error) {
	out := CommentMentionPushDigest{From: []string{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var userID string
		err := tx.QueryRowContext(ctx, `SELECT t.user_id,
				EXISTS (SELECT 1 FROM push_shown p WHERE p.target_id=t.id AND p.collapse=$2 AND p.alerted_at>now()-make_interval(secs => $3))
			FROM session_push_targets t WHERE t.id=$1`,
			targetID, PushCodeCommentMention+":"+spaceID, quietAfterAlert.Seconds()).Scan(&userID, &out.Quiet)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT COALESCE(u.username,''), s.name
			FROM space_comment_mentions cm
			JOIN spaces s ON s.id = cm.space_id
			LEFT JOIN users u ON u.id = cm.actor_user_id
			WHERE cm.mentioned_user_id = $1
			  AND cm.space_id = $2
			  AND cm.read_at IS NULL
			  AND cm.created_at > now() - make_interval(secs => $3)
			  AND misty_sees_artifact(cm.artifact_id, $1)
			ORDER BY cm.created_at DESC
			LIMIT $4`, userID, spaceID, pushDigestAge.Seconds(), MaxPushDigestMessages)
		if err != nil {
			return err
		}
		defer rows.Close()
		seen := map[string]bool{}
		for rows.Next() {
			var from, spaceName string
			if err := rows.Scan(&from, &spaceName); err != nil {
				return err
			}
			out.Count++
			if out.Space == "" {
				out.Space = spaceName
			}
			if from != "" && !seen[from] {
				seen[from] = true
				out.From = append(out.From, from)
			}
		}
		return rows.Err()
	})
	return out, err
}
