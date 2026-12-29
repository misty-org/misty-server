package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	MinBotGroupMembers   = 2
	MaxBotGroupMembers   = 10
	maxBotGroupBodyBytes = 64 << 10
	maxBotGroupReport    = 12_000
	AccountTopicBotGroup = "bot_group"
)

type OwnerBotGroup struct {
	ID          string     `json:"id"`
	OwnerUserID string     `json:"owner_user_id"`
	Name        string     `json:"name"`
	BotIDs      []string   `json:"bot_ids"`
	Revision    int64      `json:"revision"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type OwnerBotGroupMessage struct {
	ID           string `json:"id"`
	GroupID      string `json:"group_id"`
	OwnerUserID  string `json:"owner_user_id"`
	SenderKind   string `json:"sender_kind"`
	SenderBotID  string `json:"sender_bot_id,omitempty"`
	TargetBotID  string `json:"target_bot_id,omitempty"`
	ExchangeID   string `json:"exchange_id,omitempty"`
	Body         string `json:"body"`
	TaintPrivate bool   `json:"taint_private"`
	TaintOutside bool   `json:"taint_outside"`
	// TaintSources names what the Bot had read when it said this.
	TaintSources json.RawMessage `json:"taint_sources"`
	CreatedAt    time.Time       `json:"created_at"`
}

type CreateBotGroupInput struct {
	ID     string
	Name   string
	BotIDs []string
}

type UpdateBotGroupInput struct {
	Name             *string
	BotIDs           []string
	Archived         *bool
	ExpectedRevision int64
}

type PostBotGroupMessageInput struct {
	ID           string
	SenderKind   string // "owner" or "bot"
	SenderBotID  string
	TargetBotID  string
	ExchangeID   string
	Body         string
	TaintPrivate bool
	TaintOutside bool
	TaintSources json.RawMessage
}

const ownerBotGroupColumns = `id, owner_user_id, name, bot_ids, revision, archived_at, created_at, updated_at`

func scanOwnerBotGroup(scanner interface{ Scan(...any) error }) (*OwnerBotGroup, error) {
	var (
		g        OwnerBotGroup
		archived sql.NullTime
	)
	if err := scanner.Scan(&g.ID, &g.OwnerUserID, &g.Name, pq.Array(&g.BotIDs), &g.Revision, &archived, &g.CreatedAt, &g.UpdatedAt); err != nil {
		return nil, err
	}
	if archived.Valid {
		t := archived.Time
		g.ArchivedAt = &t
	}
	return &g, nil
}

func validateOwnerBotsForGroupTx(ctx context.Context, tx *sql.Tx, userID string, rawIDs []string) ([]string, error) {
	botIDs := cleanStringList(rawIDs, 128)
	if len(botIDs) < MinBotGroupMembers || len(botIDs) > MaxBotGroupMembers {
		return nil, ErrOwnerSyncInvalid
	}
	var owned int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM owner_bots
		WHERE owner_user_id = $1 AND id = ANY($2) AND archived_at IS NULL`,
		userID, pq.Array(botIDs)).Scan(&owned); err != nil {
		return nil, err
	}
	if owned != len(botIDs) {
		return nil, ErrOwnerSyncForbidden
	}
	return botIDs, nil
}

func (db *Database) CreateBotGroup(ctx context.Context, userID string, in CreateBotGroupInput) (*OwnerBotGroup, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 128 {
		return nil, ErrOwnerSyncInvalid
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "bgrp_" + uuid.NewString()
	}
	var out *OwnerBotGroup
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		botIDs, err := validateOwnerBotsForGroupTx(ctx, tx, userID, in.BotIDs)
		if err != nil {
			return err
		}
		g, err := scanOwnerBotGroup(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_groups (id, owner_user_id, name, bot_ids)
			VALUES ($1, $2, $3, $4)
			RETURNING `+ownerBotGroupColumns, id, userID, name, pq.Array(botIDs)))
		if err != nil {
			return err
		}
		out = g
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotGroup, ID: g.ID})
	})
	return out, err
}

func (db *Database) ListBotGroups(ctx context.Context, userID string, includeArchived bool) ([]OwnerBotGroup, error) {
	out := []OwnerBotGroup{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+ownerBotGroupColumns+`
			FROM owner_bot_groups
			WHERE owner_user_id = $1 AND ($2 = true OR archived_at IS NULL)
			ORDER BY updated_at DESC, id ASC`, userID, includeArchived)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			g, err := scanOwnerBotGroup(rows)
			if err != nil {
				return err
			}
			out = append(out, *g)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) GetBotGroup(ctx context.Context, userID, groupID string) (*OwnerBotGroup, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotGroup
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		g, err := scanOwnerBotGroup(tx.QueryRowContext(ctx, `SELECT `+ownerBotGroupColumns+`
			FROM owner_bot_groups WHERE id = $1 AND owner_user_id = $2`, groupID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		out = g
		return err
	})
	return out, err
}

func (db *Database) UpdateBotGroup(ctx context.Context, userID, groupID string, in UpdateBotGroupInput) (*OwnerBotGroup, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotGroup
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanOwnerBotGroup(tx.QueryRowContext(ctx, `SELECT `+ownerBotGroupColumns+`
			FROM owner_bot_groups WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, groupID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if in.ExpectedRevision > 0 && cur.Revision != in.ExpectedRevision {
			out = cur
			return ErrOwnerSyncConflict
		}
		name := cur.Name
		if in.Name != nil {
			name = strings.TrimSpace(*in.Name)
		}
		if name == "" || len(name) > 128 {
			return ErrOwnerSyncInvalid
		}
		botIDs := cur.BotIDs
		if in.BotIDs != nil {
			botIDs, err = validateOwnerBotsForGroupTx(ctx, tx, userID, in.BotIDs)
			if err != nil {
				return err
			}
		}
		setArchived := in.Archived != nil
		archiveVal := setArchived && *in.Archived
		updated, err := scanOwnerBotGroup(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_groups
			SET name = $3, bot_ids = $4,
				archived_at = CASE WHEN $5 = false THEN archived_at WHEN $6 = true THEN COALESCE(archived_at, now()) ELSE NULL END,
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND revision = $7
			RETURNING `+ownerBotGroupColumns, groupID, userID, name, pq.Array(botIDs), setArchived, archiveVal, cur.Revision))
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotGroup, ID: groupID})
	})
	return out, err
}

func (db *Database) PostBotGroupMessage(ctx context.Context, userID, groupID string, in PostBotGroupMessageInput) (*OwnerBotGroupMessage, error) {
	var out *OwnerBotGroupMessage
	err := db.serviceTx(ctx, func(tx *sql.Tx) (err error) {
		out, err = postBotGroupMessageTx(ctx, tx, userID, strings.TrimSpace(groupID), in)
		return err
	})
	return out, err
}

func postBotGroupMessageTx(ctx context.Context, tx *sql.Tx, userID, groupID string, in PostBotGroupMessageInput) (*OwnerBotGroupMessage, error) {
	body := strings.TrimSpace(in.Body)
	senderKind := cmp.Or(strings.TrimSpace(in.SenderKind), "owner")
	senderBot := strings.TrimSpace(in.SenderBotID)
	targetBot := strings.TrimSpace(in.TargetBotID)
	if groupID == "" || body == "" || len(body) > maxBotGroupBodyBytes || (senderKind != "owner" && senderKind != "bot") ||
		(senderKind == "bot" && senderBot == "") {
		return nil, ErrOwnerSyncInvalid
	}
	group, err := scanOwnerBotGroup(tx.QueryRowContext(ctx, `SELECT `+ownerBotGroupColumns+`
		FROM owner_bot_groups WHERE id = $1 AND owner_user_id = $2 AND archived_at IS NULL`, groupID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOwnerSyncNotFound
	}
	if err != nil {
		return nil, err
	}
	if senderKind == "bot" && !slices.Contains(group.BotIDs, senderBot) {
		return nil, ErrOwnerSyncForbidden
	}
	if targetBot != "" && !slices.Contains(group.BotIDs, targetBot) {
		return nil, ErrOwnerSyncInvalid
	}
	sources, ok := normalizeJSONArray(in.TaintSources)
	if !ok {
		return nil, ErrOwnerSyncInvalid
	}
	var msg OwnerBotGroupMessage
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO owner_bot_group_messages (
			id, group_id, owner_user_id, sender_kind, sender_bot_id, target_bot_id,
			exchange_id, body, taint_private, taint_outside, taint_sources
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb)
		RETURNING id, group_id, owner_user_id, sender_kind, sender_bot_id, target_bot_id,
			exchange_id, body, taint_private, taint_outside, taint_sources, created_at
	`, cmp.Or(strings.TrimSpace(in.ID), "bgmsg_"+uuid.NewString()), groupID, userID, senderKind, senderBot, targetBot,
		strings.TrimSpace(in.ExchangeID), body, in.TaintPrivate, in.TaintOutside, string(sources)).Scan(
		&msg.ID, &msg.GroupID, &msg.OwnerUserID, &msg.SenderKind, &msg.SenderBotID, &msg.TargetBotID,
		&msg.ExchangeID, &msg.Body, &msg.TaintPrivate, &msg.TaintOutside, &msg.TaintSources, &msg.CreatedAt); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_groups SET updated_at = now() WHERE id = $1`, groupID); err != nil {
		return nil, err
	}
	return &msg, notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotGroup, ID: groupID})
}

// BotGroupConversation answers the one conversation a Bot has for a group, and makes it under id when there is none yet.
func (db *Database) BotGroupConversation(ctx context.Context, userID, groupID, botID, id string) (*BotConversation, error) {
	var out *BotConversation
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		group, err := scanOwnerBotGroup(tx.QueryRowContext(ctx, `SELECT `+ownerBotGroupColumns+`
			FROM owner_bot_groups WHERE id = $1 AND owner_user_id = $2 AND archived_at IS NULL FOR UPDATE`, groupID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if !slices.Contains(group.BotIDs, botID) {
			return ErrOwnerSyncInvalid
		}
		known, err := idsTx(ctx, tx, `UPDATE owner_bot_conversations SET archived_at=NULL
			WHERE owner_user_id=$1 AND group_id=$2 AND bot_id=$3 RETURNING id`, userID, groupID, botID)
		if err != nil {
			return err
		}
		if len(known) > 0 {
			id = known[0]
		} else {
			id = strings.TrimSpace(id)
			if err := ensureBotConversationTx(ctx, tx, userID, botID, id, group.Name); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_conversations SET group_id=$3 WHERE owner_user_id=$1 AND id=$2`,
				userID, id, groupID); err != nil {
				return err
			}
		}
		if out, err = botConversationTx(ctx, tx, userID, id); err != nil {
			return err
		}
		return tellBotConversationTx(ctx, tx, userID, id)
	})
	return out, err
}

// answerGroupTx posts what a Bot reports in the group its conversation belongs to.
func answerGroupTx(ctx context.Context, tx *sql.Tx, userID string, job *OwnerBotJob) error {
	var groupID string
	err := tx.QueryRowContext(ctx, `SELECT c.group_id FROM owner_bot_conversations c
		JOIN owner_bot_groups g ON g.id=c.group_id AND g.archived_at IS NULL AND c.bot_id=ANY(g.bot_ids)
		WHERE c.owner_user_id=$1 AND c.id=$2 AND c.bot_id=$3`, userID, job.SessionID, job.BotID).Scan(&groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var report struct {
		Done string `json:"done"`
	}
	_ = json.Unmarshal(job.ReportJSON, &report)
	said := []rune(strings.TrimSpace(report.Done))
	if len(said) > maxBotGroupReport {
		said = append(said[:maxBotGroupReport-1], '…')
	}
	_, err = postBotGroupMessageTx(ctx, tx, userID, groupID, PostBotGroupMessageInput{
		SenderKind: "bot", SenderBotID: job.BotID, Body: cmp.Or(string(said), "I couldn't finish this."),
		TaintPrivate: job.TaintPrivate, TaintOutside: job.TaintOutside, TaintSources: job.TaintSources,
	})
	return err
}

func (db *Database) ListBotGroupMessages(ctx context.Context, userID, groupID string, limit int) ([]OwnerBotGroupMessage, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	out := []OwnerBotGroupMessage{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM owner_bot_groups WHERE id = $1 AND owner_user_id = $2)`, groupID, userID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrOwnerSyncNotFound
		}
		// A Bot's words were found in its conversation of the group, so they are left out when that read a Space the run
		// doesn't work in.
		spaces, family := runWorkArgs(ctx)
		seen := []string{}
		seenBots := []string{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var chatID, botID string
			err := rows.Scan(&chatID, &botID)
			seen, seenBots = append(seen, chatID), append(seenBots, botID)
			return err
		}, `SELECT c.id, c.bot_id FROM owner_bot_conversations c WHERE c.owner_user_id = $1 AND c.group_id = $2`+
			workOfChat.ownWorkSQL("c.id", "$3", "$4"), userID, groupID, spaces, family); err != nil {
			return err
		}
		if err := noteRunWorkTx(ctx, tx, workOfChat, seen); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, group_id, owner_user_id, sender_kind, sender_bot_id, target_bot_id,
				exchange_id, body, taint_private, taint_outside, taint_sources, created_at
			FROM (
				SELECT * FROM owner_bot_group_messages
				WHERE group_id = $1 AND owner_user_id = $2 AND ($4::text[] IS NULL OR sender_bot_id = '' OR sender_bot_id = ANY($5))
				ORDER BY created_at DESC, id DESC LIMIT $3
			) newest
			ORDER BY created_at ASC, id ASC`, groupID, userID, limit, spaces, pq.Array(seenBots))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m OwnerBotGroupMessage
			if err := rows.Scan(&m.ID, &m.GroupID, &m.OwnerUserID, &m.SenderKind, &m.SenderBotID, &m.TargetBotID,
				&m.ExchangeID, &m.Body, &m.TaintPrivate, &m.TaintOutside, &m.TaintSources, &m.CreatedAt); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}
