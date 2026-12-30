package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	// AccountTopicAgentMessages notifies the owner's connected devices that an agent relay message changed.
	AccountTopicAgentMessages = "agent_messages"

	MaxOwnerAgentMessageBodyBytes = 1 << 20 // 1 MiB
	MaxOwnerAgentMessageIDLen     = 128
	MaxOwnerAgentMessageConvLen   = 256
	MaxOwnerAgentMessageLabelLen  = 256
	MaxOwnerAgentMessagesList     = 200
	OwnerAgentMessageTTL          = 24 * time.Hour
)

var (
	ErrOwnerAgentMessageInvalid        = errors.New("invalid owner agent message")
	ErrOwnerAgentMessageNotFound       = errors.New("owner agent message not found")
	ErrOwnerAgentMessageAlreadyReplied = errors.New("owner agent message is already finished")
	ErrOwnerAgentMessageExpired        = errors.New("owner agent message has expired")
	ErrOwnerAgentMessageWrongDevice    = errors.New("device does not match target device")
)

type OwnerAgentMessage struct {
	ID                 string     `json:"id"`
	OwnerUserID        string     `json:"owner_user_id"`
	FromDeviceID       string     `json:"from_device_id"`
	FromConversationID string     `json:"from_conversation_id"`
	FromLabel          string     `json:"from_label"`
	ToDeviceID         string     `json:"to_device_id"`
	ToConversationID   string     `json:"to_conversation_id"`
	ToLabel            string     `json:"to_label"`
	Body               string     `json:"body"`
	ReplyToID          *string    `json:"reply_to_id,omitempty"`
	WaitForReply       bool       `json:"wait_for_reply"`
	Status             string     `json:"status"`
	ReplyBody          *string    `json:"reply_body,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	DeliveredAt        *time.Time `json:"delivered_at,omitempty"`
	RepliedAt          *time.Time `json:"replied_at,omitempty"`
}

type SendOwnerAgentMessageInput struct {
	ID                 string
	FromDeviceID       string
	FromConversationID string
	FromLabel          string
	ToDeviceID         string
	ToConversationID   string
	ToLabel            string
	Body               string
	ReplyToID          *string
	WaitForReply       bool
}

type ReplyOwnerAgentMessageInput struct {
	ReplyBody string
	Status    string // "replied" (default) or "failed"
}

type ListOwnerAgentMessagesFilter struct {
	ID             string
	FromDeviceID   string
	ToDeviceID     string
	ConversationID string
	Status         string
	Limit          int
}

const ownerAgentMessageColumns = `id, owner_user_id, from_device_id, from_conversation_id, from_label,
	to_device_id, to_conversation_id, to_label, body, reply_to_id, wait_for_reply, status, reply_body,
	created_at, delivered_at, replied_at`

func scanOwnerAgentMessage(scanner interface{ Scan(...any) error }) (*OwnerAgentMessage, error) {
	var (
		m           OwnerAgentMessage
		replyToID   sql.NullString
		replyBody   sql.NullString
		deliveredAt sql.NullTime
		repliedAt   sql.NullTime
	)
	if err := scanner.Scan(
		&m.ID,
		&m.OwnerUserID,
		&m.FromDeviceID,
		&m.FromConversationID,
		&m.FromLabel,
		&m.ToDeviceID,
		&m.ToConversationID,
		&m.ToLabel,
		&m.Body,
		&replyToID,
		&m.WaitForReply,
		&m.Status,
		&replyBody,
		&m.CreatedAt,
		&deliveredAt,
		&repliedAt,
	); err != nil {
		return nil, err
	}
	m.CreatedAt = m.CreatedAt.UTC()
	if replyToID.Valid && replyToID.String != "" {
		v := replyToID.String
		m.ReplyToID = &v
	}
	if replyBody.Valid {
		v := replyBody.String
		m.ReplyBody = &v
	}
	if deliveredAt.Valid {
		t := deliveredAt.Time.UTC()
		m.DeliveredAt = &t
	}
	if repliedAt.Valid {
		t := repliedAt.Time.UTC()
		m.RepliedAt = &t
	}
	return &m, nil
}

func validOwnerAgentMessageStatus(status string) bool {
	switch status {
	case "queued", "delivered", "replied", "expired", "failed":
		return true
	default:
		return false
	}
}

func cleanAgentMessageKey(raw string, maxLen int) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, "\x00", ""))
	if trimmed == "" || len(trimmed) > maxLen || strings.ContainsAny(trimmed, "\r\n\t") {
		return ""
	}
	return trimmed
}

func cleanAgentDeviceKey(raw string) string {
	return strings.ToLower(cleanAgentMessageKey(raw, MaxOwnerAgentMessageIDLen))
}

// requireOwnedConfirmedDeviceTx verifies that deviceID belongs to userID, is confirmed, and is not revoked.
func requireOwnedConfirmedDeviceTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) error {
	if deviceID == "" {
		return ErrOwnerAgentMessageInvalid
	}
	var confirmed, revoked bool
	err := tx.QueryRowContext(ctx, `
		SELECT confirmed_at IS NOT NULL, revoked_at IS NOT NULL
		FROM account_devices
		WHERE user_id = $1 AND device_id = $2
	`, userID, deviceID).Scan(&confirmed, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return err
	}
	if revoked {
		return ErrDeviceRevoked
	}
	if !confirmed {
		return ErrDeviceNotConfirmed
	}
	return nil
}

func expireStaleOwnerAgentMessagesTx(ctx context.Context, tx *sql.Tx, userID string) error {
	cutoff := time.Now().UTC().Add(-OwnerAgentMessageTTL)
	_, err := tx.ExecContext(ctx, `
		UPDATE owner_agent_messages
		SET status = 'expired'
		WHERE owner_user_id = $1
		  AND status = 'queued'
		  AND created_at < $2
	`, userID, cutoff)
	return err
}

// SendOwnerAgentMessage queues a cross-computer work-agent message belonging strictly to userID.
// Both from_device_id and to_device_id are verified to belong to userID and be confirmed and non-revoked.
// Returns the persisted message and whether the target computer currently has live host presence.
func (db *Database) SendOwnerAgentMessage(
	ctx context.Context,
	userID string,
	in SendOwnerAgentMessageInput,
) (*OwnerAgentMessage, bool, error) {
	fromDev := cleanAgentDeviceKey(in.FromDeviceID)
	toDev := cleanAgentDeviceKey(in.ToDeviceID)
	fromConv := cleanAgentMessageKey(in.FromConversationID, MaxOwnerAgentMessageConvLen)
	toConv := cleanAgentMessageKey(in.ToConversationID, MaxOwnerAgentMessageConvLen)
	if fromDev == "" || toDev == "" || fromConv == "" || toConv == "" {
		return nil, false, ErrOwnerAgentMessageInvalid
	}
	if fromDev == toDev && fromConv == toConv {
		return nil, false, ErrOwnerAgentMessageInvalid
	}

	id := cleanAgentMessageKey(in.ID, MaxOwnerAgentMessageIDLen)
	if id == "" {
		id = "amsg_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}

	fromLabel := sanitizeMeta(in.FromLabel, MaxOwnerAgentMessageLabelLen)
	toLabel := sanitizeMeta(in.ToLabel, MaxOwnerAgentMessageLabelLen)
	body := RedactOwnerDraftSecrets(in.Body)
	if strings.TrimSpace(body) == "" || len(body) > MaxOwnerAgentMessageBodyBytes || !utf8.ValidString(body) {
		return nil, false, ErrOwnerAgentMessageInvalid
	}

	var replyTo sql.NullString
	if in.ReplyToID != nil {
		cleaned := cleanAgentMessageKey(*in.ReplyToID, MaxOwnerAgentMessageIDLen)
		if cleaned != "" {
			replyTo = sql.NullString{String: cleaned, Valid: true}
		}
	}

	var (
		out          *OwnerAgentMessage
		targetOnline bool
	)
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		if err := requireOwnedConfirmedDeviceTx(ctx, tx, userID, fromDev); err != nil {
			return err
		}
		if err := requireOwnedConfirmedDeviceTx(ctx, tx, userID, toDev); err != nil {
			return err
		}
		if replyTo.Valid {
			var exists bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(
					SELECT 1 FROM owner_agent_messages
					WHERE id = $1 AND owner_user_id = $2
				)
			`, replyTo.String, userID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return ErrOwnerAgentMessageNotFound
			}
		}
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM device_presence
				WHERE user_id = $1 AND device_id = $2 AND role = 'host'
			)
		`, userID, toDev).Scan(&targetOnline); err != nil {
			return err
		}

		row := tx.QueryRowContext(ctx, `
			INSERT INTO owner_agent_messages (
				id, owner_user_id, from_device_id, from_conversation_id, from_label,
				to_device_id, to_conversation_id, to_label, body, reply_to_id,
				wait_for_reply, status
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'queued')
			RETURNING `+ownerAgentMessageColumns,
			id, userID, fromDev, fromConv, fromLabel,
			toDev, toConv, toLabel, body, replyTo, in.WaitForReply,
		)
		msg, err := scanOwnerAgentMessage(row)
		if err != nil {
			return err
		}
		out = msg
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAgentMessages})
	})
	return out, targetOnline, err
}
