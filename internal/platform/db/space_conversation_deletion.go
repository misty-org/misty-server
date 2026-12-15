package db

import (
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

	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.file_id,a.upload_id,
		COALESCE(c.logical_bytes,0)
		FROM space_message_attachments a
		LEFT JOIN space_storage_contributions c ON c.space_id=a.space_id AND c.source_kind='attachment'
			AND c.source_id=a.id AND c.state IN ('active','recovery')
		WHERE a.space_id=$1 AND a.message_id=ANY($2::text[]) FOR UPDATE OF a`, spaceID, pqStringArray(messageIDs))
	if err != nil {
		return err
	}
	if err := releaseMessageAttachmentsTx(ctx, tx, spaceID, rows); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_events WHERE entity_id=ANY($1::text[])`, pqStringArray(messageIDs)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM space_messages WHERE space_id=$1 AND id=ANY($2::text[])`, spaceID, pqStringArray(messageIDs))
	return err
}

func releaseMessageAttachmentsTx(ctx context.Context, tx *sql.Tx, spaceID string, rows *sql.Rows) error {
	type attachmentCleanup struct {
		id, fileID, uploadID string
		bytes                int64
	}
	items := []attachmentCleanup{}
	for rows.Next() {
		var item attachmentCleanup
		if err := rows.Scan(&item.id, &item.fileID, &item.uploadID, &item.bytes); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	var released int64
	for _, item := range items {
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_item_aliases WHERE space_id=$1 AND target_kind='attachment' AND target_id=$2`, spaceID, item.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_storage_contributions SET state='released',released_at=NOW(),updated_at=NOW()
			WHERE space_id=$1 AND source_kind='attachment' AND source_id=$2 AND state IN ('active','recovery')`, spaceID, item.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_message_attachments SET lifecycle_state='deleted',deleted_at=NOW(),recover_until=NULL WHERE id=$1`, item.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET state='deleted',version=version+1,updated_at=NOW() WHERE id=$1`, item.uploadID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE library_files f SET lifecycle_state='deleted',deleted_at=NOW(),version=version+1,updated_at=NOW()
			WHERE f.id=$1
			  AND NOT EXISTS(SELECT 1 FROM space_message_attachments a WHERE a.file_id=f.id AND a.id<>$2 AND a.lifecycle_state IN ('ready','recovery'))
			  AND NOT EXISTS(SELECT 1 FROM space_note_assets n WHERE n.file_id=f.id AND n.lifecycle_state IN ('ready','recovery'))`, item.fileID, item.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE library_blobs b SET lifecycle_state='deleted',deleted_at=NOW(),version=version+1,updated_at=NOW()
			WHERE b.id=(SELECT blob_id FROM library_files WHERE id=$1)
			  AND NOT EXISTS(SELECT 1 FROM library_files f WHERE f.blob_id=b.id AND f.lifecycle_state<>'deleted')
			  AND NOT EXISTS(SELECT 1 FROM space_artifact_versions av WHERE av.blob_key=b.r2_object_key)`, item.fileID); err != nil {
			return err
		}
		released += item.bytes
	}
	if released > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE space_storage_usage SET used_bytes=GREATEST(0,used_bytes-$1),version=version+1,updated_at=NOW() WHERE space_id=$2`, released, spaceID); err != nil {
			return err
		}
	}
	return nil
}

const unsentAttachmentQuery = `SELECT a.id,a.file_id,a.upload_id,
		COALESCE(c.logical_bytes,0)
		FROM space_message_attachments a
		LEFT JOIN space_storage_contributions c ON c.space_id=a.space_id AND c.source_kind='attachment'
			AND c.source_id=a.id AND c.state IN ('active','recovery')
		WHERE a.space_id=$1 AND a.message_id IS NULL AND a.task_id IS NULL AND a.lifecycle_state='ready'`

func (db *Database) DiscardUnsentAttachment(ctx context.Context, userID, spaceID, uploadID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, unsentAttachmentQuery+` AND a.upload_id=$2 AND a.uploader_user_id=$3 FOR UPDATE OF a`, spaceID, uploadID, userID)
		if err != nil {
			return err
		}
		return releaseMessageAttachmentsTx(ctx, tx, spaceID, rows)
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
		if err := rows.Close(); err != nil {
			return err
		}
		for _, item := range found {
			attachment, err := tx.QueryContext(ctx, unsentAttachmentQuery+` AND a.id=$2 FOR UPDATE OF a`, item.spaceID, item.id)
			if err != nil {
				return err
			}
			if err := releaseMessageAttachmentsTx(ctx, tx, item.spaceID, attachment); err != nil {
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
		if main, err := mainChannelTx(ctx, tx, conversationID); err != nil || main {
			if err == nil {
				err = ErrSpaceForbidden
			}
			return err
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
		if !permissions.Has(PermissionChannelsManage) && !(audience == ChannelAudienceDirect && left) {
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
