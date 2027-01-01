package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// MarkUnreadFromMessage moves the user's read position backward to just before messageID.
func (db *Database) MarkUnreadFromMessage(ctx context.Context, userID, spaceID, messageID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var seq int64
		var conversationID, threadRootID string
		err := tx.QueryRowContext(ctx, `SELECT seq,COALESCE(conversation_id,''),COALESCE(thread_root_id,'')
			FROM space_messages WHERE id=$1 AND space_id=$2`, messageID, spaceID).Scan(&seq, &conversationID, &threadRootID)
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
		targetSeq := seq - 1
		if targetSeq < 0 {
			targetSeq = 0
		}
		switch {
		case threadRootID != "":
			if _, err := tx.ExecContext(ctx, `INSERT INTO read_positions(user_id,thread_root_id,read_message_seq)
				VALUES($1,$2,$3) ON CONFLICT(user_id,place_id) DO UPDATE
				SET read_message_seq=excluded.read_message_seq,updated_at=NOW()`, userID, threadRootID, targetSeq); err != nil {
				return err
			}
		case conversationID != "":
			if _, err := tx.ExecContext(ctx, `INSERT INTO read_positions(conversation_id,user_id,read_message_seq)
				VALUES($1,$2,$3) ON CONFLICT(user_id,place_id) DO UPDATE
				SET read_message_seq=excluded.read_message_seq,updated_at=NOW()`, conversationID, userID, targetSeq); err != nil {
				return err
			}
		default:
			if _, err := tx.ExecContext(ctx, `UPDATE space_members SET read_message_seq=$3
				WHERE space_id=$1 AND user_id=$2`, spaceID, userID, targetSeq); err != nil {
				return err
			}
		}
		payload := map[string]any{"user_id": userID, "conversation_id": conversationID, "seq": targetSeq, "unread": true}
		if threadRootID != "" {
			payload["thread_root_id"] = threadRootID
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "read.updated", "", payload)
		return err
	})
}

type SavedMessage struct {
	SpaceID        string    `json:"space_id"`
	SpaceName      string    `json:"space_name"`
	ConversationID string    `json:"conversation_id,omitempty"`
	ChannelName    string    `json:"channel_name"`
	MessageID      string    `json:"message_id"`
	SenderName     string    `json:"sender_name"`
	Preview        string    `json:"preview"`
	Note           string    `json:"note,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	SavedAt        time.Time `json:"saved_at"`
}

func (db *Database) SaveMessageForLater(ctx context.Context, userID, spaceID, messageID, note string) (*SavedMessage, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > 200 {
		return nil, ErrSpaceInvalid
	}
	var out *SavedMessage
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var conversationID, threadRootID, senderName, spaceName, channelName string
		var raw []byte
		var createdAt time.Time
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(m.conversation_id,''),COALESCE(m.thread_root_id,''),
			COALESCE(u.username,''),m.content,m.created_at,s.name,
			COALESCE(NULLIF(c.title,''),NULLIF(s.general_channel_name,''),'general')
			FROM space_messages m
			JOIN spaces s ON s.id=m.space_id
			LEFT JOIN space_conversations c ON c.id=m.conversation_id
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE m.id=$1 AND m.space_id=$2`, messageID, spaceID).
			Scan(&conversationID, &threadRootID, &senderName, &raw, &createdAt, &spaceName, &channelName)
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
		var savedAt time.Time
		if err := tx.QueryRowContext(ctx, `INSERT INTO user_saved_messages(user_id,space_id,conversation_id,message_id,note,saved_at)
			VALUES($1,$2,NULLIF($3,''),$4,$5,NOW())
			ON CONFLICT(user_id,message_id) DO UPDATE SET note=excluded.note,saved_at=NOW()
			RETURNING saved_at`, userID, spaceID, conversationID, messageID, note).Scan(&savedAt); err != nil {
			return err
		}
		_, _ = recordSpaceEventTx(ctx, tx, spaceID, userID, "read.saved_updated", messageID, map[string]any{"message_id": messageID})
		out = &SavedMessage{
			SpaceID: spaceID, SpaceName: spaceName, ConversationID: conversationID,
			ChannelName: channelName, MessageID: messageID, SenderName: senderName,
			Preview: spaceSearchMessageText(string(raw)), Note: note,
			CreatedAt: createdAt, SavedAt: savedAt,
		}
		return nil
	})
	return out, err
}

func (db *Database) UnsaveMessage(ctx context.Context, userID, messageID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var spaceID string
		err := tx.QueryRowContext(ctx, `DELETE FROM user_saved_messages WHERE user_id=$1 AND message_id=$2 RETURNING space_id`, userID, messageID).Scan(&spaceID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, _ = recordSpaceEventTx(ctx, tx, spaceID, userID, "read.saved_updated", messageID, map[string]any{"message_id": messageID})
		return nil
	})
}

func (db *Database) ListSavedMessages(ctx context.Context, userID string) ([]SavedMessage, error) {
	items := []SavedMessage{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT sv.space_id,s.name,COALESCE(sv.conversation_id,''),
			COALESCE(NULLIF(c.title,''),NULLIF(s.general_channel_name,''),'general'),
			sv.message_id,COALESCE(u.username,''),m.content::text,sv.note,m.created_at,sv.saved_at,COALESCE(m.thread_root_id,'')
			FROM user_saved_messages sv
			JOIN space_messages m ON m.id=sv.message_id
			JOIN spaces s ON s.id=sv.space_id AND s.lifecycle_state='active'
			LEFT JOIN space_conversations c ON c.id=sv.conversation_id
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE sv.user_id=$1
			ORDER BY sv.saved_at DESC LIMIT 100`, userID)
		if err != nil {
			return err
		}
		type cand struct {
			item   SavedMessage
			rootID string
		}
		cands := []cand{}
		for rows.Next() {
			var c cand
			var raw string
			if err := rows.Scan(&c.item.SpaceID, &c.item.SpaceName, &c.item.ConversationID, &c.item.ChannelName,
				&c.item.MessageID, &c.item.SenderName, &raw, &c.item.Note, &c.item.CreatedAt, &c.item.SavedAt, &c.rootID); err != nil {
				rows.Close()
				return err
			}
			c.item.Preview = spaceSearchMessageText(raw)
			cands = append(cands, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		chats := newRunChats()
		for _, c := range cands {
			if err := threadAccessTx(ctx, tx, userID, c.item.SpaceID, c.item.ConversationID); err != nil {
				continue
			}
			rootCheck := c.rootID
			if rootCheck == "" {
				rootCheck = c.item.MessageID
			}
			if err := canViewThreadTx(ctx, tx, userID, c.item.SpaceID, c.item.ConversationID, rootCheck); err != nil {
				continue
			}
			if shows, err := chats.mayShowTx(ctx, tx, c.item.SpaceID); err != nil {
				return err
			} else if !shows {
				continue
			}
			chats.show(c.item.SpaceID, c.item.ConversationID)
			items = append(items, c.item)
		}
		return chats.noteTx(ctx, tx)
	})
	return items, err
}

type UnreadChannelSummary struct {
	SpaceID          string     `json:"space_id"`
	SpaceName        string     `json:"space_name"`
	ConversationID   string     `json:"conversation_id,omitempty"`
	Title            string     `json:"title"`
	Audience         string     `json:"audience"`
	UnreadCount      int64      `json:"unread_count"`
	MentionCount     int64      `json:"mention_count"`
	LatestSenderName string     `json:"latest_sender_name,omitempty"`
	LatestPreview    string     `json:"latest_preview,omitempty"`
	LatestAt         *time.Time `json:"latest_at,omitempty"`
}

// UnreadChannelsCatchUp returns every joined readable channel across all active Spaces with unread messages.
func (db *Database) UnreadChannelsCatchUp(ctx context.Context, userID string) ([]UnreadChannelSummary, error) {
	out := []UnreadChannelSummary{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT s.id,s.name,COALESCE(NULLIF(s.general_channel_name,''),'general')
			FROM spaces s JOIN space_members sm ON sm.space_id=s.id
			WHERE sm.user_id=$1 AND s.lifecycle_state='active'
			  AND (NOT s.require_second_factor OR EXISTS(SELECT 1 FROM account_second_factors f WHERE f.user_id=$1 AND f.confirmed_at IS NOT NULL))
			ORDER BY s.name`, userID)
		if err != nil {
			return err
		}
		type spaceRow struct{ id, name, general string }
		spaceRows := []spaceRow{}
		for rows.Next() {
			var sr spaceRow
			if err := rows.Scan(&sr.id, &sr.name, &sr.general); err != nil {
				rows.Close()
				return err
			}
			spaceRows = append(spaceRows, sr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		chats := newRunChats()
		for _, sp := range spaceRows {
			if reads, err := chats.mayShowTx(ctx, tx, sp.id); err != nil {
				return err
			} else if !reads {
				continue
			}
			convs, everyoneUnread, everyoneMentions, err := db.SpaceConversationsWithCounts(ctx, userID, sp.id)
			if err != nil {
				continue
			}
			if everyoneUnread > 0 {
				item := UnreadChannelSummary{
					SpaceID: sp.id, SpaceName: sp.name, Title: sp.general, Audience: ChannelAudienceSpace,
					UnreadCount: everyoneUnread, MentionCount: everyoneMentions,
				}
				var raw string
				var at time.Time
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(u.username,''),m.content::text,m.created_at
					FROM space_messages m LEFT JOIN users u ON u.id=m.sender_user_id
					WHERE m.space_id=$1 AND m.conversation_id IS NULL AND m.thread_root_id IS NULL
					ORDER BY m.seq DESC LIMIT 1`, sp.id).Scan(&item.LatestSenderName, &raw, &at); err == nil {
					item.LatestPreview = spaceSearchMessageText(raw)
					item.LatestAt = &at
				}
				chats.show(sp.id, "")
				out = append(out, item)
			}
			for _, conv := range convs {
				if conv.UnreadCount <= 0 || !conv.Joined || conv.Kind == ChannelKindVoice {
					continue
				}
				title := conv.Title
				if title == "" && (conv.Audience == ChannelAudienceDirect || conv.Audience == ChannelAudienceGroup) {
					names := []string{}
					for _, p := range conv.Participants {
						if p.UserID != userID && p.Name != "" {
							names = append(names, p.Name)
						}
					}
					if len(names) > 0 {
						title = strings.Join(names, ", ")
					} else {
						title = "Direct message"
					}
				}
				item := UnreadChannelSummary{
					SpaceID: sp.id, SpaceName: sp.name, ConversationID: conv.ID,
					Title: title, Audience: conv.Audience,
					UnreadCount: conv.UnreadCount, MentionCount: conv.MentionCount,
					LatestAt: conv.LastMessageAt,
				}
				var raw string
				var at time.Time
				if err := tx.QueryRowContext(ctx, `SELECT COALESCE(u.username,''),m.content::text,m.created_at
					FROM space_messages m LEFT JOIN users u ON u.id=m.sender_user_id
					WHERE m.space_id=$1 AND m.conversation_id=$2 AND m.thread_root_id IS NULL
					ORDER BY m.seq DESC LIMIT 1`, sp.id, conv.ID).Scan(&item.LatestSenderName, &raw, &at); err == nil {
					item.LatestPreview = spaceSearchMessageText(raw)
					item.LatestAt = &at
				}
				chats.show(sp.id, conv.ID)
				out = append(out, item)
			}
		}
		return chats.noteTx(ctx, tx)
	})
	return out, err
}
