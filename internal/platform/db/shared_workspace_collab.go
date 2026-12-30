package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lib/pq"
)

const (
	// SharedWorkspaceReactionEvent announces an added or removed reaction on a shared workspace turn.
	SharedWorkspaceReactionEvent = "shared_workspace.reaction"
	// SharedWorkspaceTypingEvent is an ephemeral heartbeat showing who is typing in a shared workspace chat.
	SharedWorkspaceTypingEvent = "shared_workspace.typing"

	maxSharedTurnReactions = 100
)

// SharedTurnReaction is an aggregated emoji reaction on one shared workspace turn.
type SharedTurnReaction struct {
	Emoji       string   `json:"emoji"`
	Count       int      `json:"count"`
	UserIDs     []string `json:"user_ids"`
	ReactedByMe bool     `json:"reacted_by_me,omitempty"`
}

// SharedTurnReactionMap maps turn IDs to their aggregated emoji reactions.
type SharedTurnReactionMap map[string][]SharedTurnReaction

func normalizeSharedReactionEmoji(emoji string) (string, error) {
	emoji = strings.TrimSpace(emoji)
	if emoji == "" || !utf8.ValidString(emoji) || len([]byte(emoji)) > 64 || utf8.RuneCountInString(emoji) > 16 {
		return nilString, ErrSpaceInvalid
	}
	for _, r := range emoji {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return nilString, ErrSpaceInvalid
		}
	}
	return emoji, nil
}

const nilString = ""

func sharedTurnReactionsTx(ctx context.Context, tx *sql.Tx, turnID, viewerUserID string) ([]SharedTurnReaction, error) {
	out := []SharedTurnReaction{}
	err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var item SharedTurnReaction
		if err := rows.Scan(&item.Emoji, &item.Count, pq.Array(&item.UserIDs), &item.ReactedByMe); err != nil {
			return err
		}
		if item.UserIDs == nil {
			item.UserIDs = []string{}
		}
		out = append(out, item)
		return nil
	}, `SELECT emoji,count(*),ARRAY_AGG(user_id ORDER BY created_at,user_id),bool_or(user_id=$2)
		FROM space_shared_turn_reactions WHERE turn_id=$1
		GROUP BY emoji ORDER BY min(created_at),emoji`, turnID, viewerUserID)
	return out, err
}

func reactionEventPayload(reactions []SharedTurnReaction) []map[string]any {
	out := make([]map[string]any, 0, len(reactions))
	for _, item := range reactions {
		out = append(out, map[string]any{
			"emoji":    item.Emoji,
			"count":    item.Count,
			"user_ids": item.UserIDs,
		})
	}
	return out
}

// ListSharedTurnReactions returns all reactions for turns in a shared workspace (or one chat when chatID is set).
func (db *Database) ListSharedTurnReactions(ctx context.Context, userID, spaceID, workspaceID, chatID string) (SharedTurnReactionMap, error) {
	if chatID != "" && !sharedIDPattern.MatchString(chatID) {
		return nil, ErrSpaceInvalid
	}
	out := SharedTurnReactionMap{}
	err := db.readShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx) error {
		query := `SELECT r.turn_id,r.emoji,count(*),ARRAY_AGG(r.user_id ORDER BY r.created_at,r.user_id),bool_or(r.user_id=$2)
			FROM space_shared_turn_reactions r
			JOIN space_shared_turns t ON t.id=r.turn_id
			WHERE r.workspace_id=$1`
		args := []any{workspaceID, userID}
		if chatID != "" {
			query += ` AND t.chat_id=$3`
			args = append(args, chatID)
		}
		query += ` GROUP BY r.turn_id,r.emoji ORDER BY r.turn_id,min(r.created_at),r.emoji`
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var turnID string
			var item SharedTurnReaction
			if err := rows.Scan(&turnID, &item.Emoji, &item.Count, pq.Array(&item.UserIDs), &item.ReactedByMe); err != nil {
				return err
			}
			if item.UserIDs == nil {
				item.UserIDs = []string{}
			}
			out[turnID] = append(out[turnID], item)
			return nil
		}, query, args...)
	})
	return out, err
}

// SetSharedTurnReaction adds or removes one emoji reaction by userID on a shared workspace turn and broadcasts a Space event.
func (db *Database) SetSharedTurnReaction(ctx context.Context, userID, spaceID, workspaceID, turnID, emoji string, add bool) ([]SharedTurnReaction, error) {
	if !sharedIDPattern.MatchString(turnID) {
		return nil, ErrSpaceInvalid
	}
	cleanEmoji, err := normalizeSharedReactionEmoji(emoji)
	if err != nil {
		return nil, err
	}
	var out []SharedTurnReaction
	err = db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		var chatID string
		if err := tx.QueryRowContext(ctx, `SELECT chat_id FROM space_shared_turns WHERE id=$1 AND workspace_id=$2 FOR NO KEY UPDATE`, turnID, w.ID).Scan(&chatID); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		if add {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_turn_reactions(turn_id,workspace_id,space_id,user_id,emoji)
				SELECT $1,$2,$3,$4,$5 WHERE (SELECT count(*) FROM space_shared_turn_reactions WHERE turn_id=$1)<$6
				ON CONFLICT(turn_id,user_id,emoji) DO NOTHING`,
				turnID, w.ID, spaceID, userID, cleanEmoji, maxSharedTurnReactions); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_turn_reactions WHERE turn_id=$1 AND user_id=$2 AND emoji=$3`,
			turnID, userID, cleanEmoji); err != nil {
			return err
		}
		out, err = sharedTurnReactionsTx(ctx, tx, turnID, userID)
		if err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, SharedWorkspaceReactionEvent, w.ID, map[string]any{
			"workspace_id": w.ID,
			"chat_id":      chatID,
			"turn_id":      turnID,
			"emoji":        cleanEmoji,
			"added":        add,
			"user_id":      userID,
			"reactions":    reactionEventPayload(out),
		})
		return err
	})
	return out, err
}

// ToggleSharedTurnReaction adds the reaction if absent or removes it if already set by userID, broadcasting a Space event.
func (db *Database) ToggleSharedTurnReaction(ctx context.Context, userID, spaceID, workspaceID, turnID, emoji string) ([]SharedTurnReaction, bool, error) {
	if !sharedIDPattern.MatchString(turnID) {
		return nil, false, ErrSpaceInvalid
	}
	cleanEmoji, err := normalizeSharedReactionEmoji(emoji)
	if err != nil {
		return nil, false, err
	}
	var out []SharedTurnReaction
	var added bool
	err = db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		var chatID string
		if err := tx.QueryRowContext(ctx, `SELECT chat_id FROM space_shared_turns WHERE id=$1 AND workspace_id=$2 FOR NO KEY UPDATE`, turnID, w.ID).Scan(&chatID); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_shared_turn_reactions WHERE turn_id=$1 AND user_id=$2 AND emoji=$3)`,
			turnID, userID, cleanEmoji).Scan(&exists); err != nil {
			return err
		}
		if exists {
			added = false
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_shared_turn_reactions WHERE turn_id=$1 AND user_id=$2 AND emoji=$3`,
				turnID, userID, cleanEmoji); err != nil {
				return err
			}
		} else {
			added = true
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_turn_reactions(turn_id,workspace_id,space_id,user_id,emoji)
				SELECT $1,$2,$3,$4,$5 WHERE (SELECT count(*) FROM space_shared_turn_reactions WHERE turn_id=$1)<$6
				ON CONFLICT(turn_id,user_id,emoji) DO NOTHING`,
				turnID, w.ID, spaceID, userID, cleanEmoji, maxSharedTurnReactions); err != nil {
				return err
			}
		}
		out, err = sharedTurnReactionsTx(ctx, tx, turnID, userID)
		if err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, SharedWorkspaceReactionEvent, w.ID, map[string]any{
			"workspace_id": w.ID,
			"chat_id":      chatID,
			"turn_id":      turnID,
			"emoji":        cleanEmoji,
			"added":        added,
			"user_id":      userID,
			"reactions":    reactionEventPayload(out),
		})
		return err
	})
	return out, added, err
}

// SharedChatTyping prepares an ephemeral realtime event announcing that userID is typing (or stopped) in a shared chat.
// Nothing is persisted in the database.
func (db *Database) SharedChatTyping(ctx context.Context, userID, spaceID, workspaceID, chatID string, active bool) (*SharedLive, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID != "" && !sharedIDPattern.MatchString(chatID) {
		return nil, ErrSpaceInvalid
	}
	var live *SharedLive
	err := db.readShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx) error {
		event := SpaceEvent{
			SpaceID:     spaceID,
			EventType:   SharedWorkspaceTypingEvent,
			ActorUserID: userID,
			EntityID:    workspaceID,
		}
		var err error
		event.Payload, err = json.Marshal(map[string]any{
			"workspace_id": workspaceID,
			"chat_id":      chatID,
			"user_id":      userID,
			"active":       active,
		})
		if err != nil {
			return err
		}
		// Allocate a sequence ID so realtime clients deduplicate cleanly without storing ephemeral typing rows.
		if err := tx.QueryRowContext(ctx, `SELECT nextval('space_events_id_seq'),now()`).Scan(&event.ID, &event.CreatedAt); err != nil {
			return err
		}
		recipients, err := idsTx(ctx, tx, `SELECT user_id FROM space_members WHERE space_id=$1 AND user_id<>$2 AND misty_sees_shared_workspace($3, user_id)`, spaceID, userID, workspaceID)
		if err != nil {
			return err
		}
		live = &SharedLive{Event: event, UserIDs: recipients}
		return nil
	})
	return live, err
}
