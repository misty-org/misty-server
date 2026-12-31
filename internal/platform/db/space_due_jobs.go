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

const (
	maxScheduledMessagesPerUser = 50
	maxMessageRemindersPerUser  = 100
)

type ScheduledMessage struct {
	ID               string        `json:"id"`
	SpaceID          string        `json:"space_id"`
	ConversationID   string        `json:"conversation_id,omitempty"`
	ThreadRootID     string        `json:"thread_root_id,omitempty"`
	UserID           string        `json:"user_id"`
	Content          []MessageSpan `json:"content"`
	ArtifactIDs      []string      `json:"artifact_ids,omitempty"`
	AttachmentIDs    []string      `json:"attachment_ids,omitempty"`
	ReplyToMessageID string        `json:"reply_to_message_id,omitempty"`
	Silent           bool          `json:"silent,omitempty"`
	SendAt           time.Time     `json:"send_at"`
	Status           string        `json:"status"`
	ErrorText        string        `json:"error_text,omitempty"`
	SentMessageID    string        `json:"sent_message_id,omitempty"`
	CreatedAt        time.Time     `json:"created_at"`
	UpdatedAt        time.Time     `json:"updated_at"`
}

type NewScheduledMessage struct {
	SpaceID          string
	ConversationID   string
	ThreadRootID     string
	Content          []MessageSpan
	ArtifactIDs      []string
	AttachmentIDs    []string
	ReplyToMessageID string
	Silent           bool
	SendAt           time.Time
}

func (db *Database) CreateScheduledMessage(ctx context.Context, userID string, in NewScheduledMessage) (*ScheduledMessage, error) {
	now := time.Now().UTC()
	sendAt := in.SendAt.UTC()
	if !sendAt.After(now.Add(10*time.Second)) || sendAt.After(now.Add(366*24*time.Hour)) {
		return nil, ErrSpaceInvalid
	}
	in.ArtifactIDs = uniqueSpaceIDs(in.ArtifactIDs)
	in.AttachmentIDs = uniqueSpaceIDs(in.AttachmentIDs)
	if err := validateMessageWithReferences(in.Content, len(in.ArtifactIDs)+len(in.AttachmentIDs)); err != nil {
		return nil, err
	}
	out := &ScheduledMessage{
		ID: "sched_" + uuid.NewString(), SpaceID: in.SpaceID, ConversationID: in.ConversationID,
		ThreadRootID: in.ThreadRootID, UserID: userID, Content: in.Content,
		ArtifactIDs: in.ArtifactIDs, AttachmentIDs: in.AttachmentIDs,
		ReplyToMessageID: in.ReplyToMessageID, Silent: in.Silent, SendAt: sendAt, Status: "pending",
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, in.SpaceID, in.ConversationID); err != nil {
			return err
		}
		if in.ThreadRootID != "" {
			if err := canViewThreadTx(ctx, tx, userID, in.SpaceID, in.ConversationID, in.ThreadRootID); err != nil {
				return err
			}
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_scheduled_messages WHERE user_id=$1 AND status='pending'`, userID).Scan(&count); err != nil {
			return err
		}
		if count >= maxScheduledMessagesPerUser {
			return ErrSpaceLimit
		}
		raw, _ := json.Marshal(in.Content)
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_scheduled_messages(id,space_id,conversation_id,thread_root_id,user_id,content,artifact_ids,attachment_ids,reply_to_message_id,silent,send_at)
			VALUES($1,$2,NULLIF($3,''),NULLIF($4,''),$5,$6,$7,$8,NULLIF($9,''),$10,$11)
			RETURNING created_at,updated_at`,
			out.ID, in.SpaceID, in.ConversationID, in.ThreadRootID, userID, raw, pq.Array(in.ArtifactIDs), pq.Array(in.AttachmentIDs), in.ReplyToMessageID, in.Silent, sendAt).
			Scan(&out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		_, _ = recordSpaceEventTx(ctx, tx, in.SpaceID, userID, "read.scheduled_updated", out.ID, map[string]any{"scheduled_id": out.ID})
		return nil
	})
	return out, err
}

func (db *Database) ListScheduledMessages(ctx context.Context, userID, spaceID string) ([]ScheduledMessage, error) {
	items := []ScheduledMessage{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,COALESCE(conversation_id,''),COALESCE(thread_root_id,''),user_id,
			content,artifact_ids,attachment_ids,COALESCE(reply_to_message_id,''),silent,send_at,status,error_text,COALESCE(sent_message_id,''),created_at,updated_at
			FROM space_scheduled_messages
			WHERE user_id=$1 AND status IN ('pending','failed') AND ($2='' OR space_id=$2)
			ORDER BY send_at ASC,id ASC`, userID, strings.TrimSpace(spaceID))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item ScheduledMessage
			var raw []byte
			if err := rows.Scan(&item.ID, &item.SpaceID, &item.ConversationID, &item.ThreadRootID, &item.UserID,
				&raw, pq.Array(&item.ArtifactIDs), pq.Array(&item.AttachmentIDs), &item.ReplyToMessageID, &item.Silent,
				&item.SendAt, &item.Status, &item.ErrorText, &item.SentMessageID, &item.CreatedAt, &item.UpdatedAt); err != nil {
				return err
			}
			_ = json.Unmarshal(raw, &item.Content)
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}

func (db *Database) UpdateScheduledMessage(ctx context.Context, userID, id string, content []MessageSpan, sendAt *time.Time) (*ScheduledMessage, error) {
	if len(content) == 0 && sendAt == nil {
		return nil, ErrSpaceInvalid
	}
	var out *ScheduledMessage
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var item ScheduledMessage
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT id,space_id,COALESCE(conversation_id,''),COALESCE(thread_root_id,''),user_id,
			content,artifact_ids,attachment_ids,COALESCE(reply_to_message_id,''),silent,send_at,status,error_text,COALESCE(sent_message_id,''),created_at,updated_at
			FROM space_scheduled_messages WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID).
			Scan(&item.ID, &item.SpaceID, &item.ConversationID, &item.ThreadRootID, &item.UserID,
				&raw, pq.Array(&item.ArtifactIDs), pq.Array(&item.AttachmentIDs), &item.ReplyToMessageID, &item.Silent,
				&item.SendAt, &item.Status, &item.ErrorText, &item.SentMessageID, &item.CreatedAt, &item.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if item.Status != "pending" && item.Status != "failed" {
			return ErrSpaceInvalid
		}
		_ = json.Unmarshal(raw, &item.Content)
		if len(content) > 0 {
			if err := validateMessageWithReferences(content, len(item.ArtifactIDs)+len(item.AttachmentIDs)); err != nil {
				return err
			}
			item.Content = content
		}
		if sendAt != nil {
			t := sendAt.UTC()
			if !t.After(time.Now().UTC().Add(10 * time.Second)) {
				return ErrSpaceInvalid
			}
			item.SendAt = t
		}
		item.Status = "pending"
		item.ErrorText = ""
		nextRaw, _ := json.Marshal(item.Content)
		if err := tx.QueryRowContext(ctx, `UPDATE space_scheduled_messages
			SET content=$1,send_at=$2,status='pending',error_text='',updated_at=NOW()
			WHERE id=$3 RETURNING updated_at`, nextRaw, item.SendAt, item.ID).Scan(&item.UpdatedAt); err != nil {
			return err
		}
		_, _ = recordSpaceEventTx(ctx, tx, item.SpaceID, userID, "read.scheduled_updated", item.ID, map[string]any{"scheduled_id": item.ID})
		out = &item
		return nil
	})
	return out, err
}

func (db *Database) DeleteScheduledMessage(ctx context.Context, userID, id string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var spaceID string
		err := tx.QueryRowContext(ctx, `DELETE FROM space_scheduled_messages WHERE id=$1 AND user_id=$2 RETURNING space_id`, id, userID).Scan(&spaceID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		_, _ = recordSpaceEventTx(ctx, tx, spaceID, userID, "read.scheduled_updated", id, map[string]any{"scheduled_id": id})
		return nil
	})
}

func (db *Database) SendScheduledMessageNow(ctx context.Context, userID, id string) (*SpaceMessage, error) {
	var item ScheduledMessage
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT id,space_id,COALESCE(conversation_id,''),COALESCE(thread_root_id,''),user_id,
			content,artifact_ids,attachment_ids,COALESCE(reply_to_message_id,''),silent,send_at,status
			FROM space_scheduled_messages WHERE id=$1 AND user_id=$2 AND status IN ('pending','failed') FOR UPDATE`, id, userID).
			Scan(&item.ID, &item.SpaceID, &item.ConversationID, &item.ThreadRootID, &item.UserID,
				&raw, pq.Array(&item.ArtifactIDs), pq.Array(&item.AttachmentIDs), &item.ReplyToMessageID, &item.Silent,
				&item.SendAt, &item.Status)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		_ = json.Unmarshal(raw, &item.Content)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return db.deliverScheduledItem(ctx, item)
}

func (db *Database) deliverScheduledItem(ctx context.Context, item ScheduledMessage) (*SpaceMessage, error) {
	msg, _, sendErr := db.createSpaceMessageWithReferences(
		ctx, item.UserID, item.SpaceID, item.ConversationID,
		item.Content, item.ArtifactIDs, item.AttachmentIDs,
		item.ReplyToMessageID, item.ThreadRootID, "sched:"+item.ID,
		MessageSendOptions{Silent: item.Silent},
	)
	_ = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if sendErr != nil {
			errMsg := "Could not send message."
			if errors.Is(sendErr, ErrSpaceForbidden) {
				errMsg = "You no longer have permission to post there."
			} else if errors.Is(sendErr, ErrSpaceNotFound) {
				errMsg = "That channel or thread no longer exists."
			}
			_, _ = tx.ExecContext(ctx, `UPDATE space_scheduled_messages SET status='failed',error_text=$2,updated_at=NOW() WHERE id=$1`, item.ID, errMsg)
		} else {
			_, _ = tx.ExecContext(ctx, `UPDATE space_scheduled_messages SET status='sent',sent_message_id=$2,error_text='',updated_at=NOW() WHERE id=$1`, item.ID, msg.ID)
		}
		_, _ = recordSpaceEventTx(ctx, tx, item.SpaceID, item.UserID, "read.scheduled_updated", item.ID, map[string]any{"scheduled_id": item.ID})
		return nil
	})
	return msg, sendErr
}

// DeliverDueScheduledMessages delivers any pending scheduled messages whose send_at has passed.
func (db *Database) DeliverDueScheduledMessages(ctx context.Context) (int, error) {
	due := []ScheduledMessage{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,COALESCE(conversation_id,''),COALESCE(thread_root_id,''),user_id,
			content,artifact_ids,attachment_ids,COALESCE(reply_to_message_id,''),silent,send_at,status
			FROM space_scheduled_messages
			WHERE status='pending' AND send_at<=NOW()
			ORDER BY send_at ASC LIMIT 50`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item ScheduledMessage
			var raw []byte
			if err := rows.Scan(&item.ID, &item.SpaceID, &item.ConversationID, &item.ThreadRootID, &item.UserID,
				&raw, pq.Array(&item.ArtifactIDs), pq.Array(&item.AttachmentIDs), &item.ReplyToMessageID, &item.Silent,
				&item.SendAt, &item.Status); err != nil {
				return err
			}
			_ = json.Unmarshal(raw, &item.Content)
			due = append(due, item)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	delivered := 0
	for _, item := range due {
		if _, err := db.deliverScheduledItem(ctx, item); err == nil {
			delivered++
		}
	}
	return delivered, nil
}

type MessageReminder struct {
	ID             string     `json:"id"`
	SpaceID        string     `json:"space_id"`
	ConversationID string     `json:"conversation_id,omitempty"`
	MessageID      string     `json:"message_id"`
	Note           string     `json:"note,omitempty"`
	Preview        string     `json:"preview,omitempty"`
	SenderName     string     `json:"sender_name,omitempty"`
	RemindAt       time.Time  `json:"remind_at"`
	FiredAt        *time.Time `json:"fired_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

func (db *Database) CreateMessageReminder(ctx context.Context, userID, spaceID, messageID, note string, remindAt time.Time) (*MessageReminder, error) {
	now := time.Now().UTC()
	at := remindAt.UTC()
	if !at.After(now.Add(10*time.Second)) || at.After(now.Add(366*24*time.Hour)) {
		return nil, ErrSpaceInvalid
	}
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > 200 {
		return nil, ErrSpaceInvalid
	}
	out := &MessageReminder{ID: "rem_" + uuid.NewString(), SpaceID: spaceID, MessageID: messageID, Note: note, RemindAt: at}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var conversationID, threadRootID, senderName string
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(m.conversation_id,''),COALESCE(m.thread_root_id,''),COALESCE(u.username,''),m.content
			FROM space_messages m LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE m.id=$1 AND m.space_id=$2`, messageID, spaceID).
			Scan(&conversationID, &threadRootID, &senderName, &raw); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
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
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_message_reminders WHERE user_id=$1 AND fired_at IS NULL`, userID).Scan(&count); err != nil {
			return err
		}
		if count >= maxMessageRemindersPerUser {
			return ErrSpaceLimit
		}
		out.ConversationID = conversationID
		out.SenderName = senderName
		out.Preview = spaceSearchMessageText(string(raw))
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_message_reminders(id,space_id,conversation_id,message_id,user_id,note,remind_at)
			VALUES($1,$2,NULLIF($3,''),$4,$5,$6,$7) RETURNING created_at`,
			out.ID, spaceID, conversationID, messageID, userID, note, at).Scan(&out.CreatedAt); err != nil {
			return err
		}
		_, _ = recordSpaceEventTx(ctx, tx, spaceID, userID, "read.reminder_updated", out.ID, map[string]any{"reminder_id": out.ID})
		return nil
	})
	return out, err
}

func (db *Database) ListMessageReminders(ctx context.Context, userID string) ([]MessageReminder, error) {
	items := []MessageReminder{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT r.id,r.space_id,COALESCE(r.conversation_id,''),r.message_id,r.note,r.remind_at,r.fired_at,r.created_at,
			COALESCE(u.username,''),m.content::text,COALESCE(m.thread_root_id,'')
			FROM space_message_reminders r
			JOIN space_messages m ON m.id=r.message_id
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE r.user_id=$1 AND (r.fired_at IS NULL OR r.fired_at > NOW() - interval '7 days')
			ORDER BY r.remind_at ASC, r.id ASC LIMIT 100`, userID)
		if err != nil {
			return err
		}
		type cand struct {
			item   MessageReminder
			rootID string
		}
		cands := []cand{}
		for rows.Next() {
			var c cand
			var raw string
			if err := rows.Scan(&c.item.ID, &c.item.SpaceID, &c.item.ConversationID, &c.item.MessageID, &c.item.Note, &c.item.RemindAt, &c.item.FiredAt, &c.item.CreatedAt,
				&c.item.SenderName, &raw, &c.rootID); err != nil {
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
			items = append(items, c.item)
		}
		return nil
	})
	return items, err
}

func (db *Database) DeleteMessageReminder(ctx context.Context, userID, id string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var spaceID string
		err := tx.QueryRowContext(ctx, `DELETE FROM space_message_reminders WHERE id=$1 AND user_id=$2 RETURNING space_id`, id, userID).Scan(&spaceID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		_, _ = recordSpaceEventTx(ctx, tx, spaceID, userID, "read.reminder_updated", id, map[string]any{"reminder_id": id})
		return nil
	})
}

func (db *Database) FireDueMessageReminders(ctx context.Context) (int, error) {
	fired := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT r.id,r.space_id,COALESCE(r.conversation_id,''),r.message_id,r.user_id,r.note,
			COALESCE(u.username,''),m.content::text,COALESCE(m.thread_root_id,'')
			FROM space_message_reminders r
			JOIN space_messages m ON m.id=r.message_id
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE r.fired_at IS NULL AND r.remind_at<=NOW()
			ORDER BY r.remind_at ASC LIMIT 50`)
		if err != nil {
			return err
		}
		type dueRem struct {
			id, spaceID, convID, msgID, userID, note, senderName, preview, rootID string
		}
		list := []dueRem{}
		for rows.Next() {
			var d dueRem
			var raw string
			if err := rows.Scan(&d.id, &d.spaceID, &d.convID, &d.msgID, &d.userID, &d.note, &d.senderName, &raw, &d.rootID); err != nil {
				rows.Close()
				return err
			}
			d.preview = spaceSearchMessageText(raw)
			list = append(list, d)
		}
		rows.Close()
		for _, d := range list {
			if _, err := tx.ExecContext(ctx, `UPDATE space_message_reminders SET fired_at=NOW() WHERE id=$1`, d.id); err != nil {
				return err
			}
			// Verify user still has read access before notifying!
			if err := threadAccessTx(ctx, tx, d.userID, d.spaceID, d.convID); err != nil {
				continue
			}
			rootCheck := d.rootID
			if rootCheck == "" {
				rootCheck = d.msgID
			}
			if err := canViewThreadTx(ctx, tx, d.userID, d.spaceID, d.convID, rootCheck); err != nil {
				continue
			}
			_, _ = recordSpaceEventTx(ctx, tx, d.spaceID, d.userID, "read.reminder_fired", d.id, map[string]any{
				"reminder_id":     d.id,
				"space_id":        d.spaceID,
				"conversation_id": d.convID,
				"message_id":      d.msgID,
				"sender_name":     d.senderName,
				"preview":         d.preview,
				"note":            d.note,
			})
			fired++
		}
		return nil
	})
	return fired, err
}
