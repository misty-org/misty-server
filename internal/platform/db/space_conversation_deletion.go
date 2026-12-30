package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

func cleanupSpaceMessagesTx(ctx context.Context, tx *sql.Tx, spaceID string, messageIDs []string) error {
	messageIDs = uniqueSpaceIDs(messageIDs)
	if len(messageIDs) == 0 {
		return nil
	}

	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.blob_id,a.upload_id
		FROM space_message_attachments a
		WHERE a.space_id=$1 AND a.message_id=ANY($2::text[]) FOR UPDATE OF a`, spaceID, pqStringArray(messageIDs))
	if err != nil {
		return err
	}
	if err := releaseMessageAttachmentsTx(ctx, tx, rows); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_events WHERE entity_id=ANY($1::text[])`, pqStringArray(messageIDs)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM space_messages WHERE space_id=$1 AND id=ANY($2::text[])`, spaceID, pqStringArray(messageIDs))
	return err
}

func releaseMessageAttachmentsTx(ctx context.Context, tx *sql.Tx, rows *sql.Rows) error {
	type attachmentCleanup struct {
		id, blobID, uploadID string
	}
	items := []attachmentCleanup{}
	for rows.Next() {
		var item attachmentCleanup
		if err := rows.Scan(&item.id, &item.blobID, &item.uploadID); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for _, item := range items {
		if _, err := tx.ExecContext(ctx, `UPDATE space_message_attachments SET lifecycle_state='deleted',deleted_at=NOW(),recover_until=NULL WHERE id=$1`, item.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET state='deleted',version=version+1,updated_at=NOW() WHERE id=$1`, item.uploadID); err != nil {
			return err
		}
		if _, err := retireLibraryBlobsIfUnusedTx(ctx, tx, []string{item.blobID}); err != nil {
			return err
		}
	}
	return nil
}

const unsentAttachmentQuery = `SELECT a.id,a.blob_id,a.upload_id
		FROM space_message_attachments a
		WHERE a.space_id=$1 AND a.message_id IS NULL AND a.task_id IS NULL AND a.lifecycle_state='ready'`

func (db *Database) DiscardUnsentAttachment(ctx context.Context, userID, spaceID, uploadID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, unsentAttachmentQuery+` AND a.upload_id=$2 AND a.uploader_user_id=$3 FOR UPDATE OF a`, spaceID, uploadID, userID)
		if err != nil {
			return err
		}
		return releaseMessageAttachmentsTx(ctx, tx, rows)
	})
}

func (db *Database) DiscardStaleUnsentAttachments(ctx context.Context, olderThan time.Duration, limit int) (int, error) {
	if limit < 1 || limit > 1000 {
		limit = 250
	}
	type stale struct{ spaceID, id string }
	found := []stale{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT space_id,id FROM space_message_attachments
			WHERE message_id IS NULL AND task_id IS NULL AND lifecycle_state='ready' AND created_at<NOW()-$1::interval
			ORDER BY created_at LIMIT $2 FOR UPDATE SKIP LOCKED`, fmt.Sprintf("%d seconds", int64(olderThan.Seconds())), limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item stale
			if err := rows.Scan(&item.spaceID, &item.id); err != nil {
				rows.Close()
				return err
			}
			found = append(found, item)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, item := range found {
			attachment, err := tx.QueryContext(ctx, unsentAttachmentQuery+` AND a.id=$2 FOR UPDATE OF a`, item.spaceID, item.id)
			if err != nil {
				return err
			}
			if err := releaseMessageAttachmentsTx(ctx, tx, attachment); err != nil {
				return err
			}
		}
		return nil
	})
	return len(found), err
}

func messageIDsForConversationTx(ctx context.Context, tx *sql.Tx, spaceID, conversationID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM space_messages WHERE space_id=$1 AND conversation_id=$2 FOR UPDATE`, spaceID, conversationID)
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

func humanMemberIDsForConversationTx(ctx context.Context, tx *sql.Tx, conversationID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT user_id FROM space_conversation_members
		WHERE conversation_id=$1 `, conversationID)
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

func deleteConversationTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, conversationID string, participantUserIDs []string) error {
	ids, err := messageIDsForConversationTx(ctx, tx, spaceID, conversationID)
	if err != nil {
		return err
	}
	if err := cleanupSpaceMessagesTx(ctx, tx, spaceID, ids); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM space_conversations WHERE id=$1 AND space_id=$2`, conversationID, spaceID)
	if err != nil {
		return err
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrSpaceNotFound
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, "conversation.deleted", conversationID,
		map[string]any{"conversation_id": conversationID, "participant_user_ids": participantUserIDs})
	return err
}

func (db *Database) DeleteOrClearSpaceConversation(ctx context.Context, userID, spaceID, conversationID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		permissions, _, err := channelPermissionsTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) {
			return ErrSpaceNotFound
		}
		var audience string
		var left bool
		if err := tx.QueryRowContext(ctx, `SELECT audience,left_at IS NOT NULL
			FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`, conversationID, spaceID).
			Scan(&audience, &left); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if !permissions.Has(PermissionChannelsManage) && (audience != ChannelAudienceDirect || !left) {
			return ErrSpaceForbidden
		}
		participantUserIDs, err := humanMemberIDsForConversationTx(ctx, tx, conversationID)
		if err != nil {
			return err
		}
		readers, err := channelReadersTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		if channelReaders, ok := readers[conversationID]; ok {
			readable := []string{}
			for _, participantUserID := range participantUserIDs {
				if channelReaders[participantUserID] {
					readable = append(readable, participantUserID)
				}
			}
			participantUserIDs = readable
		}
		return deleteConversationTx(ctx, tx, spaceID, userID, conversationID, participantUserIDs)
	})
}
