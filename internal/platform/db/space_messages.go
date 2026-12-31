package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
)

type MessageSendOptions struct {
	AlsoSendToChannel bool
	Silent            bool
	ReplyNotify       *bool
}

func stripSilentPrefix(spans []MessageSpan) ([]MessageSpan, bool) {
	if len(spans) == 0 || spans[0].Type != "text" {
		return spans, false
	}
	trimmed := strings.TrimLeft(spans[0].Text, " \t")
	if !strings.HasPrefix(trimmed, "@silent") {
		return spans, false
	}
	rest := trimmed[len("@silent"):]
	if rest != "" && rest[0] != ' ' && rest[0] != '\n' && rest[0] != '\t' {
		return spans, false
	}
	rest = strings.TrimLeft(rest, " \t")
	next := append([]MessageSpan(nil), spans...)
	if rest == "" && len(next) > 1 {
		next = next[1:]
	} else {
		next[0].Text = rest
	}
	return next, true
}

func (db *Database) createSpaceMessageWithReferences(ctx context.Context, userID, spaceID, conversationID string, content []MessageSpan, artifactIDs, attachmentIDs []string, replyToMessageID, threadRootID, clientNonce string, opts ...MessageSendOptions) (*SpaceMessage, []string, error) {
	var opt MessageSendOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	if stripped, wasSilent := stripSilentPrefix(content); wasSilent {
		content = stripped
		opt.Silent = true
	}
	replyNotify := true
	if opt.ReplyNotify != nil {
		replyNotify = *opt.ReplyNotify
	}
	if opt.Silent {
		replyNotify = false
	}
	artifactIDs = uniqueSpaceIDs(artifactIDs)
	if err := validateMessageWithReferences(content, len(artifactIDs)+len(attachmentIDs)); err != nil {
		return nil, nil, err
	}
	clientNonce = strings.TrimSpace(clientNonce)
	if len(clientNonce) > 128 {
		return nil, nil, ErrSpaceInvalid
	}
	out := &SpaceMessage{ID: "msg_" + uuid.NewString(), ClientNonce: clientNonce, SpaceID: spaceID, ConversationID: conversationID, SenderUserID: userID, SenderKind: "person", Content: content, ArtifactIDs: artifactIDs, Artifacts: []MessageArtifact{}, Attachments: []MessageAttachment{}, Reactions: []SpaceMessageReaction{}, ReplyToMessageID: replyToMessageID, Silent: opt.Silent, ReplyNotify: replyNotify, ThreadRootID: threadRootID}
	attachmentIDs = uniqueSpaceIDs(attachmentIDs)
	agentMentions := []string{}
	var blockedHits []autoModHit
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		if conversationID != "" {
			if audience, err := conversationAudienceTx(ctx, tx, conversationID); err != nil {
				return err
			} else {
				out.ConversationAudience = audience
				if audience == ChannelAudienceDirect || audience == ChannelAudienceGroup {
					if err := unhideDirectTx(ctx, tx, conversationID); err != nil {
						return err
					}
				}
			}
		}
		if err := validateRoleMentionsTx(ctx, tx, userID, spaceID, conversationID, content, nil); err != nil {
			return err
		}
		if clientNonce != "" {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:message-nonce:"+userID+":"+clientNonce); err != nil {
				return err
			}
			existing, err := spaceMessageByClientNonceTx(ctx, tx, userID, clientNonce)
			if err != nil {
				return err
			}
			if existing != nil {
				if existing.SpaceID != spaceID || existing.ConversationID != conversationID {
					return ErrSpaceInvalid
				}
				existing.ClientNonce = clientNonce
				out = existing
				return nil
			}
		}
		artifacts, err := requireMessageArtifactsTx(ctx, tx, userID, spaceID, artifactIDs)
		if err != nil {
			return err
		}
		out.Artifacts = artifacts
		if threadRootID != "" {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_messages WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3 AND thread_root_id IS NULL)`, threadRootID, spaceID, conversationID).Scan(&exists); err != nil || !exists {
				return ErrSpaceInvalid
			}
			var started bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_messages WHERE thread_root_id=$1)`, threadRootID).Scan(&started); err != nil {
				return err
			}
			if !started {
				if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionThreadsCreate); err != nil {
					return err
				}
			}
			if err := ensureThreadRecordTx(ctx, tx, userID, spaceID, conversationID, threadRootID); err != nil {
				return err
			}
		}
		if replyToMessageID != "" {
			var replySender string
			if err := tx.QueryRowContext(ctx, `SELECT sender_user_id FROM space_messages WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3`, replyToMessageID, spaceID, conversationID).Scan(&replySender); err != nil {
				return ErrSpaceInvalid
			}
			out.ReplyToSenderUserID = replySender
		}
		for _, attachmentID := range attachmentIDs {
			var attachment MessageAttachment
			if err := scanMessageAttachment(tx.QueryRowContext(ctx, messageAttachmentSelect+` JOIN space_library_uploads u ON u.id=a.upload_id
				WHERE a.id=$1 AND a.space_id=$2 AND a.uploader_user_id=$3 AND a.message_id IS NULL AND a.task_id IS NULL AND a.lifecycle_state='ready'
				  AND (u.conversation_id IS NULL OR u.conversation_id=NULLIF($4,''))
				FOR UPDATE OF a`, attachmentID, spaceID, userID, conversationID), &attachment); err != nil {
				return ErrSpaceInvalid
			}
			out.Attachments = append(out.Attachments, attachment)
		}
		for _, span := range content {
			if span.UserID != "" {
				var ok bool
				query := `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`
				args := []any{spaceID, span.UserID}
				if conversationID != "" && (out.ConversationAudience == ChannelAudienceDirect || out.ConversationAudience == ChannelAudienceGroup) {
					query = `SELECT EXISTS(SELECT 1 FROM space_conversation_members cm JOIN space_conversations c ON c.id=cm.conversation_id WHERE c.space_id=$1 AND cm.user_id=$2 AND cm.conversation_id=$3)`
					args = append(args, conversationID)
				}
				if err := tx.QueryRowContext(ctx, query, args...).Scan(&ok); err != nil || !ok {
					return ErrSpaceInvalid
				}
			}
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
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_messages(id,space_id,conversation_id,sender_user_id,content,artifact_ids,reply_to_message_id,thread_root_id,silent,reply_notify,expires_at,client_nonce)
			VALUES($1,$2,NULLIF($3,''),$4,$5,$6,NULLIF($7,''),NULLIF($9,''),$10,$11,NULL,NULLIF($8,'')) RETURNING seq,created_at`, out.ID, spaceID, conversationID, userID, raw, pqStringArray(artifactIDs), replyToMessageID, clientNonce, threadRootID, opt.Silent, replyNotify).Scan(&out.Seq, &out.CreatedAt); err != nil {
			return err
		}
		if conversationID != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET updated_at=NOW() WHERE id=$1`, conversationID); err != nil {
				return err
			}
			if threadRootID == "" {
				if _, err := tx.ExecContext(ctx, `INSERT INTO read_positions(conversation_id,user_id,read_message_seq)
					VALUES($1,$2,$3) ON CONFLICT(user_id,place_id) DO UPDATE
					SET read_message_seq=GREATEST(read_positions.read_message_seq,excluded.read_message_seq),updated_at=NOW()`, conversationID, userID, out.Seq); err != nil {
					return err
				}
			}
		}
		if threadRootID != "" {
			if err := followThreadTx(ctx, tx, userID, threadRootID, out.Seq); err != nil {
				return err
			}
		}
		// Never leak private thread messages in public Space events; scope event to thread members.
		var isPrivateThread bool
		if threadRootID != "" {
			_ = tx.QueryRowContext(ctx, `SELECT is_private FROM space_threads WHERE root_message_id=$1`, threadRootID).Scan(&isPrivateThread)
		}
		for _, attachmentID := range attachmentIDs {
			if _, err := tx.ExecContext(ctx, `UPDATE space_message_attachments SET message_id=$1 WHERE id=$2`, out.ID, attachmentID); err != nil {
				return err
			}
		}
		if err := tx.QueryRowContext(ctx, `SELECT username,avatar_version,avatar_decoration FROM users WHERE id=$1`, userID).Scan(&out.SenderName, &out.SenderAvatarVersion, &out.SenderAvatarDecoration); err != nil {
			return err
		}
		out.Sender = SpaceMessageSender{Kind: "person", UserID: userID, DisplayName: out.SenderName, AvatarVersion: out.SenderAvatarVersion, AvatarDecoration: out.SenderAvatarDecoration}
		if isPrivateThread {
			members, err := idsTx(ctx, tx, `SELECT user_id FROM space_thread_members WHERE root_message_id=$1`, threadRootID)
			if err != nil {
				return err
			}
			for _, memberID := range members {
				evPayload := map[string]any{
					"id": out.ID, "seq": out.Seq, "space_id": out.SpaceID, "conversation_id": out.ConversationID,
					"sender_user_id": out.SenderUserID, "sender_name": out.SenderName, "sender_kind": out.SenderKind,
					"sender": out.Sender, "content": out.Content, "artifacts": out.Artifacts, "attachments": out.Attachments,
					"reactions": out.Reactions, "thread_root_id": out.ThreadRootID, "created_at": out.CreatedAt,
					"client_nonce": out.ClientNonce, "viewer_user_id": memberID,
				}
				if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "message.created", out.ID, evPayload); err != nil {
					return err
				}
			}
			return nil
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "message.created", out.ID, out); err != nil {
			return err
		}
		if threadRootID != "" && opt.AlsoSendToChannel && !isPrivateThread {
			channelCopy := &SpaceMessage{
				ID:                     "msg_" + uuid.NewString(),
				SpaceID:                spaceID,
				ConversationID:         conversationID,
				ConversationAudience:   out.ConversationAudience,
				SenderUserID:           userID,
				SenderKind:             "person",
				SenderName:             out.SenderName,
				SenderAvatarVersion:    out.SenderAvatarVersion,
				SenderAvatarDecoration: out.SenderAvatarDecoration,
				Sender:                 out.Sender,
				Content:                content,
				ArtifactIDs:            artifactIDs,
				Artifacts:              out.Artifacts,
				Attachments:            []MessageAttachment{},
				Reactions:              []SpaceMessageReaction{},
				ReplyToMessageID:       threadRootID,
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO space_messages(id,space_id,conversation_id,sender_user_id,content,artifact_ids,reply_to_message_id,thread_root_id,expires_at)
				VALUES($1,$2,NULLIF($3,''),$4,$5,$6,$7,NULL,NULL) RETURNING seq,created_at`,
				channelCopy.ID, spaceID, conversationID, userID, raw, pqStringArray(artifactIDs), threadRootID).Scan(&channelCopy.Seq, &channelCopy.CreatedAt); err != nil {
				return err
			}
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "message.created", channelCopy.ID, channelCopy); err != nil {
				return err
			}
		}
		if err := applyAutoModConsequencesTx(ctx, tx, spaceID, conversationID, userID, autoModHits); err != nil {
			return err
		}
		return nil
	})
	if errors.Is(err, ErrAutoModBlocked) && len(blockedHits) > 0 {
		db.recordBlockedAutoModHits(ctx, spaceID, conversationID, userID, blockedHits)
	}
	return out, agentMentions, err
}

func spaceMessageByClientNonceTx(ctx context.Context, tx *sql.Tx, userID, clientNonce string) (*SpaceMessage, error) {
	item := &SpaceMessage{}
	err := scanSpaceMessage(tx.QueryRowContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m
		LEFT JOIN users u ON u.id=m.sender_user_id
		WHERE m.sender_user_id=$1 AND m.client_nonce=$2`, userID, clientNonce), item)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := loadSpaceMessageReferencesTx(ctx, tx, item, userID); err != nil {
		return nil, err
	}
	return item, nil
}

func uniqueSpaceIDs(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func pqStringArray(values []string) string {
	if len(values) == 0 {
		return "{}"
	}
	return "{" + strings.Join(values, ",") + "}"
}

func scanSpaceMessage(scanner interface{ Scan(...any) error }, out *SpaceMessage) error {
	var raw []byte
	var files string
	if err := scanner.Scan(&out.Seq, &out.ID, &out.SpaceID, &out.ConversationID, &out.SenderUserID, &out.SenderKind, &out.SystemKind, &out.SenderName, &out.SenderAvatarVersion, &out.SenderAvatarDecoration, &raw, &files, &out.EditedAt, &out.CreatedAt, &out.ReplyToMessageID, &out.ThreadRootID, &out.Silent, &out.ReplyNotify); err != nil {
		return err
	}
	return decodeScannedSpaceMessage(out, raw, files)
}

func decodeScannedSpaceMessage(out *SpaceMessage, raw []byte, artifactIDs string) error {
	if out.SenderKind != "system" {
		out.SenderKind = "person"
	}
	out.Sender = SpaceMessageSender{Kind: out.SenderKind, UserID: out.SenderUserID, DisplayName: out.SenderName, AvatarVersion: out.SenderAvatarVersion, AvatarDecoration: out.SenderAvatarDecoration}
	if err := json.Unmarshal(raw, &out.Content); err != nil {
		return err
	}
	out.ArtifactIDs = parsePGTextArray(artifactIDs)
	out.Artifacts = []MessageArtifact{}
	return nil
}

func parsePGTextArray(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(strings.TrimPrefix(raw, "{"), "}"), ",")
}

const spaceMessageColumns = `m.seq,m.id,m.space_id,COALESCE(m.conversation_id,''),m.sender_user_id,COALESCE(m.sender_kind,'person'),COALESCE(m.system_kind,''),COALESCE(u.username,'System'),COALESCE(u.avatar_version,0),COALESCE(u.avatar_decoration,'{}'::jsonb),m.content,m.artifact_ids::text,m.edited_at,m.created_at,COALESCE(m.reply_to_message_id,''),COALESCE(m.thread_root_id,''),m.silent,m.reply_notify`

func (db *Database) SpaceMessages(ctx context.Context, userID, spaceID string, before int64, limit int) ([]SpaceMessage, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	items := []SpaceMessage{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionMessagesRead); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE m.space_id=$1 AND m.conversation_id IS NULL AND m.thread_root_id IS NULL
			  AND NOT EXISTS (SELECT 1 FROM space_threads st WHERE st.root_message_id=m.id AND st.is_private)
			  AND ($2=0 OR m.seq<$2) ORDER BY m.seq DESC LIMIT $3`, spaceID, before, limit)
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
		if err := rows.Close(); err != nil {
			return err
		}
		if err := loadMessageListTx(ctx, tx, items, userID); err != nil {
			return err
		}
		return loadThreadSummariesTx(ctx, tx, items)
	})
	return items, err
}
