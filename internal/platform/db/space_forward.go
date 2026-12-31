package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

func loadForwardedMessagesTx(ctx context.Context, tx *sql.Tx, userID string, messages ...*SpaceMessage) error {
	if len(messages) == 0 {
		return nil
	}
	byID := make(map[string]*SpaceMessage, len(messages))
	ids := make([]string, 0, len(messages))
	for _, m := range messages {
		byID[m.ID] = m
		ids = append(ids, m.ID)
	}
	rows, err := tx.QueryContext(ctx, `SELECT m.id,COALESCE(m.forwarded_from_message_id,''),COALESCE(m.forwarded_from_conversation_id,''),
		m.forwarded_from_sender_name,m.forwarded_from_preview,m.forwarded_from_created_at,
		COALESCE(src.thread_root_id,''),COALESCE(NULLIF(c.title,''),NULLIF(s.general_channel_name,''),'general')
		FROM space_messages m
		JOIN spaces s ON s.id=m.space_id
		LEFT JOIN space_messages src ON src.id=m.forwarded_from_message_id
		LEFT JOIN space_conversations c ON c.id=m.forwarded_from_conversation_id
		WHERE m.id=ANY($1) AND (m.forwarded_from_message_id IS NOT NULL OR m.forwarded_from_preview<>'')`, pq.Array(ids))
	if err != nil {
		return err
	}
	type fwdRow struct {
		msgID, srcMsgID, srcConvID, senderName, preview, srcThreadRoot, channelName string
		createdAt                                                                   *time.Time
	}
	list := []fwdRow{}
	for rows.Next() {
		var r fwdRow
		var at sql.NullTime
		if err := rows.Scan(&r.msgID, &r.srcMsgID, &r.srcConvID, &r.senderName, &r.preview, &at, &r.srcThreadRoot, &r.channelName); err != nil {
			rows.Close()
			return err
		}
		if at.Valid {
			t := at.Time
			r.createdAt = &t
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, r := range list {
		msg := byID[r.msgID]
		if msg == nil {
			continue
		}
		accessible := false
		if r.srcMsgID != "" && userID != "" {
			if err := threadAccessTx(ctx, tx, userID, msg.SpaceID, r.srcConvID); err == nil {
				rootCheck := r.srcThreadRoot
				if rootCheck == "" {
					rootCheck = r.srcMsgID
				}
				if canViewThreadTx(ctx, tx, userID, msg.SpaceID, r.srcConvID, rootCheck) == nil {
					accessible = true
				}
			}
		}
		fwd := &ForwardedMessage{
			SenderName:       r.senderName,
			Preview:          r.preview,
			CreatedAt:        r.createdAt,
			SourceAccessible: accessible,
		}
		if accessible {
			fwd.MessageID = r.srcMsgID
			fwd.ConversationID = r.srcConvID
			fwd.ChannelName = r.channelName
		}
		msg.Forwarded = fwd
	}
	return nil
}

// ForwardSpaceMessage forwards a readable message into another writable channel/DM in the SAME Space.
func (db *Database) ForwardSpaceMessage(ctx context.Context, userID, spaceID, sourceMessageID, targetConversationID, note string) (*SpaceMessage, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > 2000 {
		return nil, ErrSpaceInvalid
	}
	out := &SpaceMessage{
		ID: "msg_" + uuid.NewString(), SpaceID: spaceID, ConversationID: targetConversationID,
		SenderUserID: userID, SenderKind: "person",
		Artifacts: []MessageArtifact{}, Attachments: []MessageAttachment{}, Reactions: []SpaceMessageReaction{},
		ReplyNotify: true,
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		// 1. Verify read access on source message in this Space.
		var srcConvID, srcThreadRoot, srcSenderName, srcChannelName, srcAudience string
		var srcRaw []byte
		var srcCreated time.Time
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(m.conversation_id,''),COALESCE(m.thread_root_id,''),
			COALESCE(u.username,'Someone'),m.content,m.created_at,
			COALESCE(NULLIF(c.title,''),NULLIF(s.general_channel_name,''),'general'),
			COALESCE(c.audience,'space')
			FROM space_messages m
			JOIN spaces s ON s.id=m.space_id
			LEFT JOIN space_conversations c ON c.id=m.conversation_id
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE m.id=$1 AND m.space_id=$2`, sourceMessageID, spaceID).
			Scan(&srcConvID, &srcThreadRoot, &srcSenderName, &srcRaw, &srcCreated, &srcChannelName, &srcAudience)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := threadAccessTx(ctx, tx, userID, spaceID, srcConvID); err != nil {
			return err
		}
		rootCheck := srcThreadRoot
		if rootCheck == "" {
			rootCheck = sourceMessageID
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, srcConvID, rootCheck); err != nil {
			return err
		}
		// 2. Verify write access on target channel/DM in the SAME Space.
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, targetConversationID); err != nil {
			return err
		}
		if targetConversationID != "" {
			if audience, err := conversationAudienceTx(ctx, tx, targetConversationID); err == nil {
				out.ConversationAudience = audience
				if audience == ChannelAudienceDirect || audience == ChannelAudienceGroup {
					_ = unhideDirectTx(ctx, tx, targetConversationID)
				}
			}
		}
		preview := spaceSearchMessageText(string(srcRaw))
		if preview == "" {
			preview = "Attachment"
		}
		if runes := []rune(preview); len(runes) > 600 {
			preview = string(runes[:600]) + "..."
		}
		// Include readable plain text fallback so phone opens forwarded messages seamlessly.
		bodyText := note
		if bodyText == "" {
			bodyText = "Forwarded from " + srcSenderName + ": " + preview
		}
		out.Content = []MessageSpan{{Type: "text", Text: bodyText}}
		if err := validateMessageWithReferences(out.Content, 0); err != nil {
			return err
		}
		raw, _ := json.Marshal(out.Content)
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_messages(
			id,space_id,conversation_id,sender_user_id,content,artifact_ids,
			forwarded_from_message_id,forwarded_from_conversation_id,forwarded_from_sender_name,forwarded_from_preview,forwarded_from_created_at
		) VALUES($1,$2,NULLIF($3,''),$4,$5,'{}',$6,NULLIF($7,''),$8,$9,$10) RETURNING seq,created_at`,
			out.ID, spaceID, targetConversationID, userID, raw, sourceMessageID, srcConvID, srcSenderName, preview, srcCreated).
			Scan(&out.Seq, &out.CreatedAt); err != nil {
			return err
		}
		if targetConversationID != "" {
			_, _ = tx.ExecContext(ctx, `UPDATE space_conversations SET updated_at=NOW() WHERE id=$1`, targetConversationID)
		}
		if err := tx.QueryRowContext(ctx, `SELECT username,avatar_version,avatar_decoration FROM users WHERE id=$1`, userID).
			Scan(&out.SenderName, &out.SenderAvatarVersion, &out.SenderAvatarDecoration); err != nil {
			return err
		}
		out.Sender = SpaceMessageSender{Kind: "person", UserID: userID, DisplayName: out.SenderName, AvatarVersion: out.SenderAvatarVersion, AvatarDecoration: out.SenderAvatarDecoration}
		// Check whether source is restricted (private channel, DM/group, or private thread) before broadcasting source link in public event.
		var isPrivateThread bool
		_ = tx.QueryRowContext(ctx, `SELECT is_private FROM space_threads WHERE root_message_id=$1`, rootCheck).Scan(&isPrivateThread)
		sourceRestricted := isPrivateThread || srcAudience != ChannelAudienceSpace
		if !sourceRestricted && srcConvID != "" {
			var hasDeny bool
			_ = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_channel_permissions WHERE conversation_id=$1 AND 'messages.read'=ANY(deny))`, srcConvID).Scan(&hasDeny)
			sourceRestricted = hasDeny
		}
		broadcastFwd := &ForwardedMessage{
			SenderName:       srcSenderName,
			Preview:          preview,
			CreatedAt:        &srcCreated,
			SourceAccessible: !sourceRestricted,
		}
		if !sourceRestricted {
			broadcastFwd.MessageID = sourceMessageID
			broadcastFwd.ConversationID = srcConvID
			broadcastFwd.ChannelName = srcChannelName
		}
		out.Forwarded = broadcastFwd
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "message.created", out.ID, out); err != nil {
			return err
		}
		// Return full source link to the forwarder (who already passed read check).
		out.Forwarded = &ForwardedMessage{
			MessageID:        sourceMessageID,
			ConversationID:   srcConvID,
			ChannelName:      srcChannelName,
			SenderName:       srcSenderName,
			Preview:          preview,
			CreatedAt:        &srcCreated,
			SourceAccessible: true,
		}
		return nil
	})
	return out, err
}

type MessageReference struct {
	MessageID      string    `json:"message_id"`
	SpaceID        string    `json:"space_id"`
	ConversationID string    `json:"conversation_id,omitempty"`
	ChannelName    string    `json:"channel_name"`
	SenderName     string    `json:"sender_name"`
	Preview        string    `json:"preview"`
	CreatedAt      time.Time `json:"created_at"`
}

func (db *Database) MessageReferencePreview(ctx context.Context, userID, spaceID, messageID string) (*MessageReference, error) {
	out := &MessageReference{MessageID: messageID, SpaceID: spaceID}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var threadRootID string
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(m.conversation_id,''),COALESCE(m.thread_root_id,''),
			COALESCE(NULLIF(c.title,''),NULLIF(s.general_channel_name,''),'general'),
			COALESCE(u.username,'Someone'),m.content,m.created_at
			FROM space_messages m
			JOIN spaces s ON s.id=m.space_id
			LEFT JOIN space_conversations c ON c.id=m.conversation_id
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE m.id=$1 AND m.space_id=$2`, messageID, spaceID).
			Scan(&out.ConversationID, &threadRootID, &out.ChannelName, &out.SenderName, &raw, &out.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := threadAccessTx(ctx, tx, userID, spaceID, out.ConversationID); err != nil {
			return err
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = messageID
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, out.ConversationID, rootCheck); err != nil {
			return err
		}
		out.Preview = spaceSearchMessageText(string(raw))
		return nil
	})
	return out, err
}

type ReactionUser struct {
	UserID        string `json:"user_id"`
	Username      string `json:"username"`
	AvatarVersion int64  `json:"avatar_version,omitempty"`
}

func (db *Database) MessageReactionUsers(ctx context.Context, userID, spaceID, messageID, emoji string) ([]ReactionUser, error) {
	emoji = strings.TrimSpace(emoji)
	if emoji == "" {
		return nil, ErrSpaceInvalid
	}
	users := []ReactionUser{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var conversationID, threadRootID string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(conversation_id,''),COALESCE(thread_root_id,'')
			FROM space_messages WHERE id=$1 AND space_id=$2`, messageID, spaceID).Scan(&conversationID, &threadRootID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := threadAccessTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		rootCheck := threadRootID
		if rootCheck == "" {
			rootCheck = messageID
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootCheck); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT r.user_id,COALESCE(u.username,'Someone'),COALESCE(u.avatar_version,0)
			FROM reactions r LEFT JOIN users u ON u.id=r.user_id
			WHERE r.target_id=$1 AND r.emoji=$2
			ORDER BY r.created_at ASC LIMIT 100`, messageID, emoji)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var u ReactionUser
			if err := rows.Scan(&u.UserID, &u.Username, &u.AvatarVersion); err != nil {
				return err
			}
			users = append(users, u)
		}
		return rows.Err()
	})
	return users, err
}
