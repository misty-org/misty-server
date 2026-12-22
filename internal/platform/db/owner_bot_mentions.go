package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

type OwnerBotMention struct {
	ID                 string    `json:"id"`
	ServerID           string    `json:"server_id"`
	OwnerUserID        string    `json:"owner_user_id"`
	BotID              string    `json:"bot_id"`
	SpaceID            string    `json:"space_id"`
	ConversationID     string    `json:"conversation_id,omitempty"`
	SourceMessageID    string    `json:"source_message_id"`
	Status             string    `json:"status"`
	DraftBody          string    `json:"draft_body"`
	PublishedMessageID string    `json:"published_message_id,omitempty"`
	Revision           int64     `json:"revision"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type CreateOwnerBotMentionInput struct {
	ID              string
	BotID           string
	SpaceID         string
	ConversationID  string
	SourceMessageID string
}

type UpdateOwnerBotMentionInput struct {
	Status           string
	DraftBody        *string
	ExpectedRevision int64
}

func scanOwnerBotMention(scanner interface{ Scan(...any) error }) (*OwnerBotMention, error) {
	var (
		m    OwnerBotMention
		conv sql.NullString
		pub  sql.NullString
	)
	if err := scanner.Scan(
		&m.ID, &m.ServerID, &m.OwnerUserID, &m.BotID, &m.SpaceID,
		&conv, &m.SourceMessageID, &m.Status, &m.DraftBody, &pub,
		&m.Revision, &m.CreatedAt, &m.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if conv.Valid {
		m.ConversationID = conv.String
	}
	if pub.Valid {
		m.PublishedMessageID = pub.String
	}
	return &m, nil
}

// CreateOwnerBotMention records an owner-only Bot @mention in a Space chat.
// It never exposes private prompts or drafts to other Space members and is
// idempotent per (owner_user_id, bot_id, space_id, source_message_id).
func (db *Database) CreateOwnerBotMention(ctx context.Context, userID string, in CreateOwnerBotMentionInput) (*OwnerBotMention, bool, error) {
	botID := strings.TrimSpace(in.BotID)
	spaceID := strings.TrimSpace(in.SpaceID)
	convID := strings.TrimSpace(in.ConversationID)
	srcMsgID := strings.TrimSpace(in.SourceMessageID)
	if botID == "" || spaceID == "" || srcMsgID == "" || len(botID) > 128 || len(spaceID) > 128 || len(srcMsgID) > 128 {
		return nil, false, ErrOwnerSyncInvalid
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "bmen_" + uuid.NewString()
	}
	var (
		out     *OwnerBotMention
		created bool
	)
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		perms, err := messagePermissionsTx(ctx, tx, userID, spaceID, convID)
		if err != nil {
			return err
		}
		if !perms.Has(PermissionMessagesRead) {
			return ErrOwnerSyncForbidden
		}
		// Verify the source message exists in this Space (and conversation when scoped).
		var msgExists bool
		if convID != "" {
			err = tx.QueryRowContext(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM space_messages
					WHERE id = $1 AND space_id = $2 AND conversation_id = $3 AND deleted_at IS NULL
				)
			`, srcMsgID, spaceID, convID).Scan(&msgExists)
		} else {
			err = tx.QueryRowContext(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM space_messages
					WHERE id = $1 AND space_id = $2 AND deleted_at IS NULL
				)
			`, srcMsgID, spaceID).Scan(&msgExists)
		}
		if err != nil {
			return err
		}
		if !msgExists {
			return ErrOwnerSyncNotFound
		}
		// Verify the Bot belongs strictly to the authenticated viewer on this server.
		var botOwner, botServer string
		bErr := tx.QueryRowContext(ctx, `
			SELECT owner_user_id, server_id FROM owner_bots
			WHERE id = $1 AND archived_at IS NULL
		`, botID).Scan(&botOwner, &botServer)
		if errors.Is(bErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if bErr != nil {
			return bErr
		}
		if botOwner != userID || botServer != serverID {
			return ErrOwnerSyncForbidden
		}
		// Return existing record on idempotent retry.
		existing, exErr := scanOwnerBotMention(tx.QueryRowContext(ctx, `
			SELECT id, server_id, owner_user_id, bot_id, space_id, conversation_id,
			       source_message_id, status, draft_body, published_message_id,
			       revision, created_at, updated_at
			FROM owner_bot_mentions
			WHERE owner_user_id = $1 AND bot_id = $2 AND space_id = $3 AND source_message_id = $4
		`, userID, botID, spaceID, srcMsgID))
		if exErr == nil && existing != nil {
			out = existing
			created = false
			return nil
		}
		if exErr != nil && !errors.Is(exErr, sql.ErrNoRows) {
			return exErr
		}
		var convArg any
		if convID != "" {
			convArg = convID
		}
		inserted, iErr := scanOwnerBotMention(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_mentions (
				id, server_id, owner_user_id, bot_id, space_id, conversation_id,
				source_message_id, status, draft_body, revision
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', '', 1)
			RETURNING id, server_id, owner_user_id, bot_id, space_id, conversation_id,
			          source_message_id, status, draft_body, published_message_id,
			          revision, created_at, updated_at
		`, id, serverID, userID, botID, spaceID, convArg, srcMsgID))
		if iErr != nil {
			return iErr
		}
		out = inserted
		created = true
		return nil
	})
	return out, created, err
}

func (db *Database) ListOwnerBotMentions(ctx context.Context, userID, botID string) ([]OwnerBotMention, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	out := []OwnerBotMention{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var botOwner, botServer string
		bErr := tx.QueryRowContext(ctx, `SELECT owner_user_id, server_id FROM owner_bots WHERE id = $1`, botID).Scan(&botOwner, &botServer)
		if errors.Is(bErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if bErr != nil {
			return bErr
		}
		if botOwner != userID || botServer != serverID {
			return ErrOwnerSyncForbidden
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT m.id, m.server_id, m.owner_user_id, m.bot_id, m.space_id, m.conversation_id,
			       m.source_message_id, m.status, m.draft_body, m.published_message_id,
			       m.revision, m.created_at, m.updated_at
			FROM owner_bot_mentions m
			WHERE m.owner_user_id = $1 AND m.server_id = $2 AND m.bot_id = $3
			  AND EXISTS (
			    SELECT 1 FROM space_members sm
			    WHERE sm.space_id = m.space_id AND sm.user_id = $1
			  )
			ORDER BY m.created_at DESC, m.id ASC
		`, userID, serverID, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			m, err := scanOwnerBotMention(rows)
			if err != nil {
				return err
			}
			out = append(out, *m)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) GetOwnerBotMention(ctx context.Context, userID, botID, mentionID string) (*OwnerBotMention, error) {
	botID = strings.TrimSpace(botID)
	mentionID = strings.TrimSpace(mentionID)
	if botID == "" || mentionID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotMention
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		m, scanErr := scanOwnerBotMention(tx.QueryRowContext(ctx, `
			SELECT id, server_id, owner_user_id, bot_id, space_id, conversation_id,
			       source_message_id, status, draft_body, published_message_id,
			       revision, created_at, updated_at
			FROM owner_bot_mentions
			WHERE id = $1
		`, mentionID))
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if scanErr != nil {
			return scanErr
		}
		if m.OwnerUserID != userID || m.ServerID != serverID || m.BotID != botID {
			return ErrOwnerSyncForbidden
		}
		out = m
		return nil
	})
	return out, err
}

func (db *Database) UpdateOwnerBotMention(ctx context.Context, userID, botID, mentionID string, in UpdateOwnerBotMentionInput) (*OwnerBotMention, error) {
	botID = strings.TrimSpace(botID)
	mentionID = strings.TrimSpace(mentionID)
	status := strings.TrimSpace(in.Status)
	if botID == "" || mentionID == "" || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	if status != "" && status != "pending" && status != "draft_ready" && status != "dismissed" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotMention
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		cur, scanErr := scanOwnerBotMention(tx.QueryRowContext(ctx, `
			SELECT id, server_id, owner_user_id, bot_id, space_id, conversation_id,
			       source_message_id, status, draft_body, published_message_id,
			       revision, created_at, updated_at
			FROM owner_bot_mentions
			WHERE id = $1
		`, mentionID))
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if scanErr != nil {
			return scanErr
		}
		if cur.OwnerUserID != userID || cur.ServerID != serverID || cur.BotID != botID {
			return ErrOwnerSyncForbidden
		}
		if cur.Status == "published" {
			out = cur
			return ErrOwnerSyncConflict
		}
		if in.ExpectedRevision > 0 && cur.Revision != in.ExpectedRevision {
			out = cur
			return ErrOwnerSyncConflict
		}
		nextStatus := cur.Status
		if status != "" {
			nextStatus = status
		}
		nextDraft := cur.DraftBody
		if in.DraftBody != nil {
			nextDraft = *in.DraftBody
			if status == "" && strings.TrimSpace(nextDraft) != "" {
				nextStatus = "draft_ready"
			}
		}
		updated, uErr := scanOwnerBotMention(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_mentions
			SET status = $2,
			    draft_body = $3,
			    revision = revision + 1,
			    updated_at = now()
			WHERE id = $1 AND revision = $4
			RETURNING id, server_id, owner_user_id, bot_id, space_id, conversation_id,
			          source_message_id, status, draft_body, published_message_id,
			          revision, created_at, updated_at
		`, mentionID, nextStatus, nextDraft, cur.Revision))
		if errors.Is(uErr, sql.ErrNoRows) {
			out = cur
			return ErrOwnerSyncConflict
		}
		if uErr != nil {
			return uErr
		}
		out = updated
		return nil
	})
	return out, err
}

func (db *Database) MarkOwnerBotMentionPublished(ctx context.Context, userID, botID, mentionID, publishedMessageID string) (*OwnerBotMention, error) {
	botID = strings.TrimSpace(botID)
	mentionID = strings.TrimSpace(mentionID)
	publishedMessageID = strings.TrimSpace(publishedMessageID)
	if botID == "" || mentionID == "" || publishedMessageID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotMention
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		updated, uErr := scanOwnerBotMention(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_mentions
			SET status = 'published',
			    published_message_id = $5,
			    revision = revision + 1,
			    updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND bot_id = $4 AND status <> 'published'
			RETURNING id, server_id, owner_user_id, bot_id, space_id, conversation_id,
			          source_message_id, status, draft_body, published_message_id,
			          revision, created_at, updated_at
		`, mentionID, userID, serverID, botID, publishedMessageID))
		if errors.Is(uErr, sql.ErrNoRows) {
			return ErrOwnerSyncConflict
		}
		if uErr != nil {
			return uErr
		}
		out = updated
		return nil
	})
	return out, err
}
