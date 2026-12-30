package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"
)

// PollPendingOwnerAgentMessages returns queued relay messages targeted to toDeviceID (oldest first).
// When claim is true, returned queued messages are atomically transitioned to 'delivered'.
func (db *Database) PollPendingOwnerAgentMessages(
	ctx context.Context,
	userID, toDeviceID string,
	claim bool,
	limit int,
) ([]OwnerAgentMessage, error) {
	target := cleanAgentDeviceKey(toDeviceID)
	if target == "" {
		return nil, ErrOwnerAgentMessageInvalid
	}
	if limit <= 0 || limit > MaxOwnerAgentMessagesList {
		limit = 50
	}
	out := []OwnerAgentMessage{}
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		if err := requireOwnedConfirmedDeviceTx(ctx, tx, userID, target); err != nil {
			return err
		}
		if err := expireStaleOwnerAgentMessagesTx(ctx, tx, userID); err != nil {
			return err
		}
		var (
			rows *sql.Rows
			err  error
		)
		if claim {
			rows, err = tx.QueryContext(ctx, `
				WITH picked AS (
					SELECT id FROM owner_agent_messages
					WHERE owner_user_id = $1 AND to_device_id = $2 AND status = 'queued'
					ORDER BY created_at ASC, id ASC
					LIMIT $3
					FOR UPDATE SKIP LOCKED
				)
				UPDATE owner_agent_messages m
				SET status = 'delivered',
				    delivered_at = COALESCE(m.delivered_at, now())
				FROM picked
				WHERE m.id = picked.id
				RETURNING `+ownerAgentMessageColumns,
				userID, target, limit,
			)
		} else {
			rows, err = tx.QueryContext(ctx, `
				SELECT `+ownerAgentMessageColumns+`
				FROM owner_agent_messages
				WHERE owner_user_id = $1 AND to_device_id = $2 AND status = 'queued'
				ORDER BY created_at ASC, id ASC
				LIMIT $3
			`, userID, target, limit)
		}
		if err != nil {
			return err
		}
		for rows.Next() {
			msg, scanErr := scanOwnerAgentMessage(rows)
			if scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			out = append(out, *msg)
		}
		return cmp.Or(rows.Err(), rows.Close())
	})
	return out, err
}

// DeliverOwnerAgentMessage marks one queued message as delivered on its exact target device.
func (db *Database) DeliverOwnerAgentMessage(
	ctx context.Context,
	userID, messageID, toDeviceID string,
) (*OwnerAgentMessage, error) {
	id := cleanAgentMessageKey(messageID, MaxOwnerAgentMessageIDLen)
	target := cleanAgentDeviceKey(toDeviceID)
	if id == "" || target == "" {
		return nil, ErrOwnerAgentMessageInvalid
	}
	var out *OwnerAgentMessage
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		if err := requireOwnedConfirmedDeviceTx(ctx, tx, userID, target); err != nil {
			return err
		}
		if err := expireStaleOwnerAgentMessagesTx(ctx, tx, userID); err != nil {
			return err
		}
		existing, err := scanOwnerAgentMessage(tx.QueryRowContext(ctx, `
			SELECT `+ownerAgentMessageColumns+`
			FROM owner_agent_messages
			WHERE owner_user_id = $1 AND id = $2
		`, userID, id))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerAgentMessageNotFound
		}
		if err != nil {
			return err
		}
		if existing.ToDeviceID != target {
			return ErrOwnerAgentMessageWrongDevice
		}
		if existing.Status == "expired" {
			return ErrOwnerAgentMessageExpired
		}
		if existing.Status != "queued" {
			out = existing
			return nil
		}
		updated, err := scanOwnerAgentMessage(tx.QueryRowContext(ctx, `
			UPDATE owner_agent_messages
			SET status = 'delivered',
			    delivered_at = COALESCE(delivered_at, now())
			WHERE owner_user_id = $1 AND id = $2 AND to_device_id = $3
			RETURNING `+ownerAgentMessageColumns,
			userID, id, target,
		))
		if err != nil {
			return err
		}
		out = updated
		return nil
	})
	return out, err
}

// ReplyOwnerAgentMessage records a reply (or failure) from the message's target device.
func (db *Database) ReplyOwnerAgentMessage(
	ctx context.Context,
	userID, messageID, responderDeviceID string,
	in ReplyOwnerAgentMessageInput,
) (*OwnerAgentMessage, error) {
	id := cleanAgentMessageKey(messageID, MaxOwnerAgentMessageIDLen)
	if id == "" {
		return nil, ErrOwnerAgentMessageInvalid
	}
	status := strings.TrimSpace(strings.ToLower(in.Status))
	if status == "" {
		status = "replied"
	}
	if status != "replied" && status != "failed" {
		return nil, ErrOwnerAgentMessageInvalid
	}
	replyBody := RedactOwnerDraftSecrets(in.ReplyBody)
	if len(replyBody) > MaxOwnerAgentMessageBodyBytes || !utf8.ValidString(replyBody) {
		return nil, ErrOwnerAgentMessageInvalid
	}
	if status == "replied" && strings.TrimSpace(replyBody) == "" {
		return nil, ErrOwnerAgentMessageInvalid
	}
	responder := cleanAgentDeviceKey(responderDeviceID)

	var out *OwnerAgentMessage
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		if responder != "" {
			if err := requireOwnedConfirmedDeviceTx(ctx, tx, userID, responder); err != nil {
				return err
			}
		}
		if err := expireStaleOwnerAgentMessagesTx(ctx, tx, userID); err != nil {
			return err
		}
		existing, err := scanOwnerAgentMessage(tx.QueryRowContext(ctx, `
			SELECT `+ownerAgentMessageColumns+`
			FROM owner_agent_messages
			WHERE owner_user_id = $1 AND id = $2
		`, userID, id))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerAgentMessageNotFound
		}
		if err != nil {
			return err
		}
		if responder != "" && existing.ToDeviceID != responder {
			return ErrOwnerAgentMessageWrongDevice
		}
		if existing.Status == "expired" {
			return ErrOwnerAgentMessageExpired
		}
		if existing.Status == "replied" || existing.Status == "failed" {
			return ErrOwnerAgentMessageAlreadyReplied
		}
		updated, err := scanOwnerAgentMessage(tx.QueryRowContext(ctx, `
			UPDATE owner_agent_messages
			SET status = $3,
			    reply_body = $4,
			    delivered_at = COALESCE(delivered_at, now()),
			    replied_at = now()
			WHERE owner_user_id = $1 AND id = $2
			RETURNING `+ownerAgentMessageColumns,
			userID, id, status, replyBody,
		))
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAgentMessages})
	})
	return out, err
}

// ListOwnerAgentMessages lists cross-computer agent messages belonging strictly to userID.
func (db *Database) ListOwnerAgentMessages(
	ctx context.Context,
	userID string,
	filter ListOwnerAgentMessagesFilter,
) ([]OwnerAgentMessage, error) {
	limit := filter.Limit
	if limit <= 0 || limit > MaxOwnerAgentMessagesList {
		limit = 50
	}
	idFilter := cleanAgentMessageKey(filter.ID, MaxOwnerAgentMessageIDLen)
	fromDev := cleanAgentDeviceKey(filter.FromDeviceID)
	toDev := cleanAgentDeviceKey(filter.ToDeviceID)
	conv := cleanAgentMessageKey(filter.ConversationID, MaxOwnerAgentMessageConvLen)
	status := strings.TrimSpace(strings.ToLower(filter.Status))
	if status != "" && !validOwnerAgentMessageStatus(status) {
		return nil, ErrOwnerAgentMessageInvalid
	}

	out := []OwnerAgentMessage{}
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		if err := expireStaleOwnerAgentMessagesTx(ctx, tx, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT `+ownerAgentMessageColumns+`
			FROM owner_agent_messages
			WHERE owner_user_id = $1
			  AND ($2 = '' OR id = $2)
			  AND ($3 = '' OR from_device_id = $3)
			  AND ($4 = '' OR to_device_id = $4)
			  AND ($5 = '' OR from_conversation_id = $5 OR to_conversation_id = $5)
			  AND ($6 = '' OR status = $6)
			ORDER BY created_at DESC, id DESC
			LIMIT $7
		`, userID, idFilter, fromDev, toDev, conv, status, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			msg, scanErr := scanOwnerAgentMessage(rows)
			if scanErr != nil {
				_ = rows.Close()
				return scanErr
			}
			out = append(out, *msg)
		}
		return cmp.Or(rows.Err(), rows.Close())
	})
	return out, err
}
