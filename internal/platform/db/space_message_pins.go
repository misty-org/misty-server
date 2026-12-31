package db

import (
	"context"
	"database/sql"
	"errors"
)

const maxPinnedMessages = 50

func requirePinRightTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) error {
	permissions, err := messagePermissionsTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return err
	}
	if !permissions.Has(PermissionMessagesRead) {
		return ErrSpaceForbidden
	}
	if permissions.Has(PermissionMessagesPin) {
		return nil
	}
	return ErrSpaceForbidden
}

func (db *Database) SetSpaceMessagePinned(ctx context.Context, userID, spaceID, conversationID, messageID string, pinned bool) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requirePinRightTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		var threadRootID string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(thread_root_id,'') FROM space_messages WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3`,
			messageID, spaceID, conversationID).Scan(&threadRootID); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = messageID
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootCheck); err != nil {
			return err
		}
		var isPrivateThread bool
		_ = tx.QueryRowContext(ctx, `SELECT is_private FROM space_threads WHERE root_message_id=$1`, rootCheck).Scan(&isPrivateThread)
		if pinned {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_messages
				WHERE space_id=$1 AND pinned_at IS NOT NULL AND COALESCE(conversation_id,'')=$2`, spaceID, conversationID).Scan(&count); err != nil {
				return err
			}
			if count >= maxPinnedMessages {
				return ErrSpaceLimit
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_messages SET pinned_at=CASE WHEN $2 THEN COALESCE(pinned_at,now()) END WHERE id=$1`, messageID, pinned); err != nil {
			return err
		}
		eventType := "message.unpinned"
		if pinned {
			eventType = "message.pinned"
		}
		if pinned && !isPrivateThread {
			_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, userID, "pinned", usernameForSystemTx(ctx, tx, userID)+" pinned a message")
		}
		return recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootCheck, eventType, messageID,
			map[string]any{"message_id": messageID, "conversation_id": conversationID, "thread_root_id": threadRootID})
	})
}

func (db *Database) SpacePinnedMessages(ctx context.Context, userID, spaceID, conversationID string) ([]SpaceMessage, error) {
	items := []SpaceMessage{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesRead); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE m.space_id=$1 AND m.pinned_at IS NOT NULL AND COALESCE(m.conversation_id,'')=$2 AND `+privateThreadVisibleSQL("m", "$4")+` ORDER BY m.pinned_at DESC LIMIT $3`, spaceID, conversationID, maxPinnedMessages, userID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceMessage
			if err := scanSpaceMessage(rows, &item); err != nil {
				rows.Close()
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		return loadMessageListTx(ctx, tx, items, userID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return items, err
}
