package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
)

func loadSpaceMessageReferencesTx(ctx context.Context, tx *sql.Tx, message *SpaceMessage, userID string) error {
	return loadMessagesReferencesTx(ctx, tx, userID, message)
}

func loadMessageListTx(ctx context.Context, tx *sql.Tx, items []SpaceMessage, userID string) error {
	messages := make([]*SpaceMessage, len(items))
	for index := range items {
		messages[index] = &items[index]
	}
	return loadMessagesReferencesTx(ctx, tx, userID, messages...)
}

// loadMessagesReferencesTx fills in what messages of one Space carry: their files, attachments and reactions.
func loadMessagesReferencesTx(ctx context.Context, tx *sql.Tx, userID string, messages ...*SpaceMessage) error {
	if len(messages) == 0 {
		return nil
	}
	byID := make(map[string]*SpaceMessage, len(messages))
	ids, artifactIDs := make([]string, 0, len(messages)), []string{}
	for _, message := range messages {
		message.Attachments, message.Reactions, message.Artifacts = []MessageAttachment{}, []SpaceMessageReaction{}, []MessageArtifact{}
		byID[message.ID] = message
		ids = append(ids, message.ID)
		artifactIDs = append(artifactIDs, message.ArtifactIDs...)
	}
	found, err := messageArtifactsTx(ctx, tx, messages[0].SpaceID, uniqueSpaceIDs(artifactIDs))
	if err != nil {
		return err
	}
	artifacts := make(map[string]MessageArtifact, len(found))
	for _, artifact := range found {
		artifacts[artifact.ID] = artifact
	}
	for _, message := range messages {
		for _, id := range message.ArtifactIDs {
			if artifact, ok := artifacts[id]; ok {
				message.Artifacts = append(message.Artifacts, artifact)
			}
		}
	}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var attachment MessageAttachment
		if err := scanMessageAttachment(rows, &attachment); err != nil {
			return err
		}
		message := byID[attachment.MessageID]
		message.Attachments = append(message.Attachments, attachment)
		return nil
	}, messageAttachmentSelect+` WHERE a.message_id=ANY($1) AND a.lifecycle_state='ready' ORDER BY a.created_at`, pq.Array(ids)); err != nil {
		return err
	}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var id string
		var reaction SpaceMessageReaction
		if err := rows.Scan(&id, &reaction.Emoji, &reaction.Count, &reaction.ReactedByMe); err != nil {
			return err
		}
		byID[id].Reactions = append(byID[id].Reactions, reaction)
		return nil
	}, `SELECT target_id,emoji,count(*),bool_or(user_id=$2) FROM reactions
		WHERE target_id=ANY($1) GROUP BY target_id,emoji ORDER BY min(created_at),emoji`, pq.Array(ids), userID); err != nil {
		return err
	}
	if err := loadForwardedMessagesTx(ctx, tx, userID, messages...); err != nil {
		return err
	}
	if err := loadPollsTx(ctx, tx, userID, messages...); err != nil {
		return err
	}
	return loadCalendarEventsTx(ctx, tx, userID, messages...)
}

func (db *Database) UpdateSpaceMessage(ctx context.Context, userID, spaceID, messageID string, content []MessageSpan, artifactIDs []string) (*SpaceMessage, error) {
	return db.updateSpaceMessage(ctx, userID, spaceID, "", messageID, content, artifactIDs)
}

func (db *Database) UpdateSpaceConversationMessage(ctx context.Context, userID, spaceID, conversationID, messageID string, content []MessageSpan, artifactIDs []string) (*SpaceMessage, error) {
	return db.updateSpaceMessage(ctx, userID, spaceID, conversationID, messageID, content, artifactIDs)
}

func (db *Database) updateSpaceMessage(ctx context.Context, userID, spaceID, conversationID, messageID string, content []MessageSpan, artifactIDs []string) (*SpaceMessage, error) {
	artifactIDs = uniqueSpaceIDs(artifactIDs)
	if err := ValidateMessage(content, artifactIDs); err != nil {
		return nil, err
	}
	var blockedHits []autoModHit
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		var sender, threadRootID string
		var previous []byte
		if err := tx.QueryRowContext(ctx, `SELECT sender_user_id,content,COALESCE(thread_root_id,'') FROM space_messages WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3 FOR NO KEY UPDATE`, messageID, spaceID, conversationID).Scan(&sender, &previous, &threadRootID); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		if sender != userID {
			return ErrSpaceForbidden
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = messageID
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootCheck); err != nil {
			return err
		}
		var previousSpans []MessageSpan
		_ = json.Unmarshal(previous, &previousSpans)
		if err := validateRoleMentionsTx(ctx, tx, userID, spaceID, conversationID, content, previousSpans); err != nil {
			return err
		}
		artifacts, err := requireMessageArtifactsTx(ctx, tx, userID, spaceID, artifactIDs)
		if err != nil {
			return err
		}
		autoModHits, err := evaluateAutoModMessageTx(ctx, tx, spaceID, conversationID, userID, content)
		if err != nil {
			return err
		}
		for _, hit := range autoModHits {
			if hit.rule.ActionBlock {
				blockedHits = autoModHits
				return ErrAutoModBlocked
			}
		}
		raw, _ := json.Marshal(content)
		var editedAt sql.NullTime
		if err := tx.QueryRowContext(ctx, `UPDATE space_messages SET content=$1,artifact_ids=$2,edited_at=NOW() WHERE id=$3 RETURNING edited_at`, raw, pqStringArray(artifactIDs), messageID).Scan(&editedAt); err != nil {
			return err
		}
		audience := ChannelAudienceSpace
		if conversationID != "" {
			if a, err := conversationAudienceTx(ctx, tx, conversationID); err == nil {
				audience = a
			}
		}
		for _, span := range content {
			if span.UserID != "" && span.UserID != sender {
				memberQuery := `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`
				memberArgs := []any{spaceID, span.UserID}
				if conversationID != "" && (audience == ChannelAudienceDirect || audience == ChannelAudienceGroup) {
					memberQuery = `SELECT EXISTS(SELECT 1 FROM space_conversation_members cm JOIN space_conversations c ON c.id=cm.conversation_id WHERE c.space_id=$1 AND cm.user_id=$2 AND cm.conversation_id=$3)`
					memberArgs = append(memberArgs, conversationID)
				}
				var allowed bool
				if err := tx.QueryRowContext(ctx, memberQuery, memberArgs...).Scan(&allowed); err != nil {
					return err
				}
				if !allowed {
					return ErrSpaceInvalid
				}
			}
		}
		var senderName string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT username FROM users WHERE id=$1),'')`, sender).Scan(&senderName); err != nil {
			return err
		}
		payload := map[string]any{
			"conversation_id": conversationID, "message_id": messageID, "content": content,
			"artifacts": artifacts, "sender_user_id": sender, "sender_name": senderName,
		}
		if editedAt.Valid {
			payload["edited_at"] = editedAt.Time
		}
		if threadRootID != "" {
			payload["thread_root_id"] = threadRootID
		}
		if err := applyAutoModConsequencesTx(ctx, tx, spaceID, conversationID, userID, autoModHits); err != nil {
			return err
		}
		return recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootCheck, "message.updated", messageID, payload)
	})
	if errors.Is(err, ErrAutoModBlocked) && len(blockedHits) > 0 {
		db.recordBlockedAutoModHits(ctx, spaceID, conversationID, userID, blockedHits)
	}
	if err != nil {
		return nil, err
	}
	out := &SpaceMessage{}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesRead); err != nil {
			return err
		}
		if err := scanSpaceMessage(tx.QueryRowContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m LEFT JOIN users u ON u.id=m.sender_user_id WHERE m.id=$1 AND m.space_id=$2 AND COALESCE(m.conversation_id,'')=$3`, messageID, spaceID, conversationID), out); err != nil {
			return err
		}
		if err := loadSpaceMessageReferencesTx(ctx, tx, out, userID); err != nil {
			return err
		}
		return loadSingleThreadSummaryTx(ctx, tx, out)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return out, err
}

func loadSingleThreadSummaryTx(ctx context.Context, tx *sql.Tx, message *SpaceMessage) error {
	if message.ThreadRootID != "" {
		return nil
	}
	items := []SpaceMessage{*message}
	if err := loadThreadSummariesTx(ctx, tx, items); err != nil {
		return err
	}
	message.ReplyCount, message.LastReplyAt = items[0].ReplyCount, items[0].LastReplyAt
	return nil
}

func spaceMessageReactionCountsTx(ctx context.Context, tx *sql.Tx, messageID string) ([]map[string]any, error) {
	rows, err := tx.QueryContext(ctx, `SELECT emoji,count(*) FROM reactions WHERE target_id=$1 GROUP BY emoji ORDER BY min(created_at),emoji`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var emoji string
		var count int
		if err := rows.Scan(&emoji, &count); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"emoji": emoji, "count": count})
	}
	return out, rows.Err()
}

func (db *Database) AddSpaceMessageReaction(ctx context.Context, userID, spaceID, messageID, emoji string) (*SpaceMessage, error) {
	return db.setSpaceMessageReaction(ctx, userID, spaceID, "", messageID, emoji, true)
}

func (db *Database) RemoveSpaceMessageReaction(ctx context.Context, userID, spaceID, messageID, emoji string) (*SpaceMessage, error) {
	return db.setSpaceMessageReaction(ctx, userID, spaceID, "", messageID, emoji, false)
}

func (db *Database) AddSpaceConversationMessageReaction(ctx context.Context, userID, spaceID, conversationID, messageID, emoji string) (*SpaceMessage, error) {
	return db.setSpaceMessageReaction(ctx, userID, spaceID, conversationID, messageID, emoji, true)
}

func (db *Database) RemoveSpaceConversationMessageReaction(ctx context.Context, userID, spaceID, conversationID, messageID, emoji string) (*SpaceMessage, error) {
	return db.setSpaceMessageReaction(ctx, userID, spaceID, conversationID, messageID, emoji, false)
}

func (db *Database) setSpaceMessageReaction(ctx context.Context, userID, spaceID, conversationID, messageID, emoji string, reacted bool) (*SpaceMessage, error) {
	emoji, err := normalizeMessageReactionEmoji(emoji)
	if err != nil {
		return nil, err
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelReactTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		var locked, threadRootID string
		if err := tx.QueryRowContext(ctx, `SELECT id,COALESCE(thread_root_id,'') FROM space_messages WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3 FOR NO KEY UPDATE`, messageID, spaceID, conversationID).Scan(&locked, &threadRootID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = messageID
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootCheck); err != nil {
			return err
		}
		if reacted {
			if strings.HasPrefix(emoji, "ce:") {
				var exists bool
				if err := tx.QueryRowContext(ctx,
					`SELECT EXISTS(SELECT 1 FROM space_custom_emoji WHERE id=$1 AND space_id=$2)`,
					strings.TrimPrefix(emoji, "ce:"), spaceID,
				).Scan(&exists); err != nil {
					return err
				}
				if !exists {
					return ErrSpaceInvalid
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO reactions(message_id,space_id,user_id,emoji)
				VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, messageID, spaceID, userID, emoji); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `DELETE FROM reactions WHERE target_id=$1 AND user_id=$2 AND emoji=$3`, messageID, userID, emoji); err != nil {
			return err
		}
		eventType := "message.reaction_removed"
		if reacted {
			eventType = "message.reaction_added"
		}
		counts, err := spaceMessageReactionCountsTx(ctx, tx, messageID)
		if err != nil {
			return err
		}
		payload := map[string]any{
			"conversation_id": conversationID, "emoji": emoji, "message_id": messageID, "reactions": counts,
		}
		if threadRootID != "" {
			payload["thread_root_id"] = threadRootID
		}
		return recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootCheck, eventType, messageID, payload)
	})
	if err != nil {
		return nil, err
	}
	return db.spaceMessageByID(ctx, userID, spaceID, conversationID, messageID)
}

func recordThreadAwareEventTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, rootID, eventType, targetID string, payload map[string]any) error {
	var isPrivate bool
	if rootID != "" {
		_ = tx.QueryRowContext(ctx, `SELECT is_private FROM space_threads WHERE root_message_id=$1`, rootID).Scan(&isPrivate)
	}
	if !isPrivate {
		_, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, eventType, targetID, payload)
		return err
	}
	members, err := idsTx(ctx, tx, `SELECT user_id FROM space_thread_members WHERE root_message_id=$1`, rootID)
	if err != nil {
		return err
	}
	for _, memberID := range members {
		scoped := make(map[string]any, len(payload)+1)
		for k, v := range payload {
			scoped[k] = v
		}
		scoped["viewer_user_id"] = memberID
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, eventType, targetID, scoped); err != nil {
			return err
		}
	}
	return nil
}

func (db *Database) spaceMessageByID(ctx context.Context, userID, spaceID, conversationID, messageID string) (*SpaceMessage, error) {
	out := &SpaceMessage{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesRead); err != nil {
			return err
		}
		if err := scanSpaceMessage(tx.QueryRowContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m LEFT JOIN users u ON u.id=m.sender_user_id WHERE m.id=$1 AND m.space_id=$2 AND COALESCE(m.conversation_id,'')=$3`, messageID, spaceID, conversationID), out); err != nil {
			return err
		}
		if err := loadSpaceMessageReferencesTx(ctx, tx, out, userID); err != nil {
			return err
		}
		return loadSingleThreadSummaryTx(ctx, tx, out)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return out, err
}

func normalizeMessageReactionEmoji(emoji string) (string, error) {
	emoji = strings.TrimSpace(emoji)
	if emoji == "" || !utf8.ValidString(emoji) || strings.ContainsAny(emoji, " \t\r\n") {
		return "", ErrSpaceInvalid
	}
	if strings.HasPrefix(emoji, "ce:") {
		if len(emoji) < 6 || len(emoji) > 48 {
			return "", ErrSpaceInvalid
		}
		for _, r := range emoji[3:] {
			if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
				return "", ErrSpaceInvalid
			}
		}
		return emoji, nil
	}
	if len([]byte(emoji)) > 32 || utf8.RuneCountInString(emoji) > 8 {
		return "", ErrSpaceInvalid
	}
	return emoji, nil
}

func (db *Database) DeleteSpaceMessage(ctx context.Context, userID, spaceID, messageID string) error {
	return db.deleteSpaceMessage(ctx, userID, spaceID, "", messageID)
}

func (db *Database) DeleteSpaceConversationMessage(ctx context.Context, userID, spaceID, conversationID, messageID string) error {
	return db.deleteSpaceMessage(ctx, userID, spaceID, conversationID, messageID)
}
