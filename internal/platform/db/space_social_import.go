package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	MaxSocialImportChannels = 50
	MaxSocialImportMessages = 5000
)

type SocialImportMessageInput struct {
	ExternalID     string   `json:"external_id"`
	AuthorName     string   `json:"author_name"`
	Text           string   `json:"text"`
	Timestamp      string   `json:"timestamp"`
	ThreadParentID string   `json:"thread_parent_id,omitempty"`
	Attachments    []string `json:"attachments,omitempty"`
}

type SocialImportChannelInput struct {
	Name     string                     `json:"name"`
	Topic    string                     `json:"topic,omitempty"`
	Messages []SocialImportMessageInput `json:"messages"`
}

type SpaceSocialBatchImportInput struct {
	ImportBatchID string                     `json:"import_batch_id"`
	Source        string                     `json:"source"` // "slack" | "discord"
	Channels      []SocialImportChannelInput `json:"channels"`
}

type SpaceSocialBatchImportResult struct {
	BatchID       string   `json:"batch_id"`
	ChannelCount  int      `json:"channel_count"`
	MessageCount  int      `json:"message_count"`
	AlreadyRan    bool     `json:"already_ran"`
	ChannelIDs    []string `json:"channel_ids"`
}

// BatchImportSpaceChannels creates Misty text channels and imports historical messages & threads
// with original timestamps and external author attribution (never creating fake user accounts).
// Strictly requires server-side PermissionChannelsManage on the Space.
func (db *Database) BatchImportSpaceChannels(ctx context.Context, userID, spaceID string, input SpaceSocialBatchImportInput) (*SpaceSocialBatchImportResult, error) {
	batchID, err := validImportBatchID(input.ImportBatchID)
	if err != nil {
		return nil, err
	}
	if len(input.Channels) == 0 || len(input.Channels) > MaxSocialImportChannels {
		return nil, ErrSpaceInvalid
	}
	totalMessages := 0
	for _, ch := range input.Channels {
		totalMessages += len(ch.Messages)
	}
	if totalMessages > MaxSocialImportMessages {
		return nil, ErrSpaceInvalid
	}
	source := strings.TrimSpace(strings.ToLower(input.Source))
	if source != "slack" && source != "discord" {
		source = "external"
	}

	var result SpaceSocialBatchImportResult
	result.BatchID = batchID

	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := lockSpaceRolesTx(ctx, tx, spaceID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}

		// Idempotency check on (space_id, batch_id)
		var existingKind string
		var existingRaw []byte
		var undoneAt sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT kind, created_ids, undone_at FROM space_import_batches WHERE space_id=$1 AND batch_id=$2 FOR UPDATE`,
			spaceID, batchID).Scan(&existingKind, &existingRaw, &undoneAt)
		if err == nil {
			if existingKind != "social" {
				return ErrSpaceConflict
			}
			var existingIDs []string
			_ = json.Unmarshal(existingRaw, &existingIDs)
			result.AlreadyRan = true
			result.ChannelIDs = existingIDs
			result.ChannelCount = len(existingIDs)
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		categoryID, err := channelCategoryOrDefaultTx(ctx, tx, spaceID, "")
		if err != nil {
			return err
		}

		createdChannelIDs := make([]string, 0, len(input.Channels))
		importedMessages := 0

		for _, ch := range input.Channels {
			title, err := normalizeConversationTitle(ch.Name)
			if err != nil {
				continue
			}
			convID := "space_conversation_" + uuid.NewString()
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversations(id,space_id,title,created_by_user_id,visible_to_space,audience,kind,category_id,position)
				VALUES($1,$2,$3,$4,TRUE,'space','text',NULLIF($5,''),(SELECT COALESCE(max(position)+1,0) FROM space_conversations
				  WHERE space_id=$2 AND category_id IS NOT DISTINCT FROM NULLIF($5,'')))`,
				convID, spaceID, title, userID, categoryID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
				SELECT $1,user_id FROM space_members WHERE space_id=$2`, convID, spaceID); err != nil {
				return err
			}

			extToMsgID := make(map[string]string, len(ch.Messages))
			for _, msg := range ch.Messages {
				text := strings.TrimSpace(msg.Text)
				if text == "" && len(msg.Attachments) == 0 {
					continue
				}
				author := strings.TrimSpace(msg.AuthorName)
				if author == "" {
					author = "Imported member"
				}
				if len(author) > 80 {
					author = author[:80]
				}
				body := fmt.Sprintf("**%s** (imported from %s)\n%s", author, source, text)
				if len(msg.Attachments) > 0 {
					body += "\n\nAttachments: " + strings.Join(msg.Attachments, ", ")
				}
				if len(body) > 16000 {
					body = body[:16000]
				}
				createdAt := time.Now().UTC()
				if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(msg.Timestamp)); err == nil {
					createdAt = ts.UTC()
				}
				msgID := "space_message_" + uuid.NewString()
				threadRoot := ""
				if msg.ThreadParentID != "" {
					if mapped, ok := extToMsgID[msg.ThreadParentID]; ok {
						threadRoot = mapped
					}
				}
				contentJSON, err := json.Marshal(map[string]any{
					"text":             body,
					"imported_source":  source,
					"imported_author":  author,
					"import_batch_id":  batchID,
					"original_sent_at": createdAt.Format(time.RFC3339),
				})
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO space_messages(id,space_id,conversation_id,sender_user_id,content,artifact_ids,reply_to_message_id,thread_root_id,expires_at,client_nonce,created_at)
					VALUES($1,$2,$3,$4,$5,'{}',NULL,NULLIF($6,''),NULL,NULL,$7)`,
					msgID, spaceID, convID, userID, contentJSON, threadRoot, createdAt); err != nil {
					return err
				}
				if msg.ExternalID != "" {
					extToMsgID[msg.ExternalID] = msgID
				}
				importedMessages++
			}
			createdChannelIDs = append(createdChannelIDs, convID)
		}

		idsJSON, err := json.Marshal(createdChannelIDs)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_import_batches(batch_id,space_id,user_id,kind,source,created_ids)
			VALUES($1,$2,$3,'social',$4,$5)`, batchID, spaceID, userID, source, idsJSON); err != nil {
			return err
		}

		result.ChannelIDs = createdChannelIDs
		result.ChannelCount = len(createdChannelIDs)
		result.MessageCount = importedMessages
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// UndoSpaceSocialImportBatch removes all channels (and their imported messages) created by an
// earlier Social import batch. Requires Space membership + PermissionChannelsManage.
func (db *Database) UndoSpaceSocialImportBatch(ctx context.Context, userID, spaceID, rawBatchID string) (*SpaceImportUndoResult, error) {
	batchID, err := validImportBatchID(rawBatchID)
	if err != nil {
		return nil, err
	}
	var removed int
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		var kind string
		var createdRaw []byte
		var undoneAt sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT kind, created_ids, undone_at
			FROM space_import_batches WHERE space_id=$1 AND batch_id=$2 FOR UPDATE`,
			spaceID, batchID).Scan(&kind, &createdRaw, &undoneAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if kind != "social" {
			return ErrSpaceNotFound
		}
		if undoneAt.Valid {
			return nil
		}
		var channelIDs []string
		if err := json.Unmarshal(createdRaw, &channelIDs); err != nil {
			return err
		}
		for _, convID := range channelIDs {
			res, err := tx.ExecContext(ctx, `DELETE FROM space_conversations WHERE space_id=$1 AND id=$2 AND audience='space'`,
				spaceID, convID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				removed++
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_import_batches SET undone_at=now() WHERE space_id=$1 AND batch_id=$2`,
			spaceID, batchID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &SpaceImportUndoResult{BatchID: batchID, RemovedCount: removed}, nil
}
