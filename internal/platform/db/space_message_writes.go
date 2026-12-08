package db

import (
	"context"
	"database/sql"
	"errors"
)

func (db *Database) deleteSpaceMessage(ctx context.Context, userID, spaceID, conversationID, messageID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		permissions, err := messagePermissionsTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) {
			return ErrSpaceForbidden
		}
		var sender, threadRootID string
		if err := tx.QueryRowContext(ctx, `SELECT sender_user_id,COALESCE(thread_root_id,'') FROM space_messages WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3 FOR UPDATE`, messageID, spaceID, conversationID).Scan(&sender, &threadRootID); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		if sender == userID && !permissions.Has(PermissionMessagesWrite) ||
			sender != userID && !permissions.Has(PermissionMessagesManage) {
			return ErrSpaceForbidden
		}
		replyIDs := []string{}
		if threadRootID == "" {
			if replyIDs, err = threadReplyIDsTx(ctx, tx, spaceID, messageID); err != nil {
				return err
			}
		}
		if err := cleanupSpaceMessagesTx(ctx, tx, spaceID, append([]string{messageID}, replyIDs...)); err != nil {
			return err
		}
		for _, replyID := range replyIDs {
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "message.deleted", replyID, map[string]any{
				"message_id": replyID, "conversation_id": conversationID, "thread_root_id": messageID,
			}); err != nil {
				return err
			}
		}
		payload := map[string]any{"message_id": messageID, "conversation_id": conversationID}
		if threadRootID != "" {
			payload["thread_root_id"] = threadRootID
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "message.deleted", messageID, payload)
		return err
	})
}

func threadReplyIDsTx(ctx context.Context, tx *sql.Tx, spaceID, rootID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM space_messages WHERE space_id=$1 AND thread_root_id=$2 FOR UPDATE`, spaceID, rootID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
