package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	AccountTopicBotExchange = "bot_exchange"
	defaultExchangeTTL      = 15 * time.Minute
)

var (
	ErrBotToBotDisabled   = errors.New("bot-to-bot exchanges are disabled for this account")
	ErrBotDelegationDepth = errors.New("bot delegation depth limit of 1 exceeded")
	ErrSameBotExchange    = errors.New("a bot cannot exchange with itself")
)

var validExchangeStates = map[string]bool{
	"pending_approval": true, "queued": true, "running": true, "completed": true,
	"refused": true, "expired": true, "canceled": true,
}

type OwnerBotExchange struct {
	ID             string          `json:"id"`
	OwnerUserID    string          `json:"owner_user_id"`
	Kind           string          `json:"kind"`
	FromBotID      string          `json:"from_bot_id"`
	ToBotID        string          `json:"to_bot_id"`
	FromJobID      string          `json:"from_job_id,omitempty"`
	ToJobID        string          `json:"to_job_id,omitempty"`
	DeviceID       string          `json:"device_id,omitempty"`
	Prompt         string          `json:"request_text"`
	Response       string          `json:"response,omitempty"`
	State          string          `json:"state"`
	EffectiveMode  string          `json:"effective_mode"`
	TaintPrivate   bool            `json:"taint_private"`
	TaintOutside   bool            `json:"taint_outside"`
	TaintSources   json.RawMessage `json:"taint_sources"`
	WorkingSeconds int             `json:"working_seconds"`
	CostCents      int             `json:"cost_cents"`
	QuestionID     string          `json:"question_id,omitempty"`
	ExpiresAt      time.Time       `json:"expires_at"`
	CreatedAt      time.Time       `json:"created_at"`
	FinishedAt     *time.Time      `json:"finished_at,omitempty"`
}

type CreateBotExchangeInput struct {
	ID           string
	Kind         string // "ask" or "delegate"
	FromBotID    string
	ToBotID      string
	FromJobID    string
	DeviceID     string
	Prompt       string
	State        string
	TaintPrivate bool
	TaintOutside bool
	TaintSources json.RawMessage
	QuestionID   string
	TTL          time.Duration
}

type UpdateBotExchangeInput struct {
	State          string
	ToJobID        *string
	Response       *string
	WorkingSeconds *int
	CostCents      *int
	QuestionID     *string
	TaintPrivate   *bool
	TaintOutside   *bool
	TaintSources   json.RawMessage
}

const ownerBotExchangeColumns = `id, owner_user_id, kind, from_bot_id, to_bot_id, from_job_id, to_job_id,
	device_id, prompt, response, state, effective_mode, taint_private, taint_outside, taint_sources,
	working_seconds, cost_cents, question_id, expires_at, created_at, finished_at`

func scanOwnerBotExchange(scanner interface{ Scan(...any) error }) (*OwnerBotExchange, error) {
	var (
		e        OwnerBotExchange
		taint    []byte
		finished sql.NullTime
	)
	if err := scanner.Scan(
		&e.ID, &e.OwnerUserID, &e.Kind, &e.FromBotID, &e.ToBotID, &e.FromJobID, &e.ToJobID,
		&e.DeviceID, &e.Prompt, &e.Response, &e.State, &e.EffectiveMode, &e.TaintPrivate, &e.TaintOutside,
		&taint, &e.WorkingSeconds, &e.CostCents, &e.QuestionID, &e.ExpiresAt, &e.CreatedAt, &finished,
	); err != nil {
		return nil, err
	}
	e.TaintSources = json.RawMessage(taint)
	if finished.Valid {
		t := finished.Time
		e.FinishedAt = &t
	}
	return &e, nil
}

// EffectiveBotExchangeMode chooses the stricter permission mode across two participating Bots.
func EffectiveBotExchangeMode(fromMode, toMode string) string {
	if PermissionModeRank(fromMode) <= PermissionModeRank(toMode) && validBotPermissionMode(fromMode) {
		return fromMode
	}
	if validBotPermissionMode(toMode) {
		return toMode
	}
	return "ask"
}

// ValidateDelegationDepth enforces depth-1 delegation: a delegated job cannot delegate again.
func ValidateDelegationDepth(kind, fromJobParentJobID string) error {
	if kind == "delegate" && strings.TrimSpace(fromJobParentJobID) != "" {
		return ErrBotDelegationDepth
	}
	return nil
}

func (db *Database) CreateBotExchange(ctx context.Context, userID string, in CreateBotExchangeInput) (*OwnerBotExchange, error) {
	kind := strings.TrimSpace(in.Kind)
	fromBot := strings.TrimSpace(in.FromBotID)
	toBot := strings.TrimSpace(in.ToBotID)
	prompt := strings.TrimSpace(in.Prompt)
	if (kind != "ask" && kind != "delegate") || fromBot == "" || toBot == "" || prompt == "" {
		return nil, ErrOwnerSyncInvalid
	}
	if fromBot == toBot {
		return nil, ErrSameBotExchange
	}
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = "queued"
	}
	if state != "pending_approval" && state != "queued" {
		return nil, ErrOwnerSyncInvalid
	}
	taint, okT := normalizeJSONArray(in.TaintSources)
	if !okT {
		return nil, ErrOwnerSyncInvalid
	}
	ttl := in.TTL
	if ttl <= 0 {
		ttl = defaultExchangeTTL
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "bxch_" + uuid.NewString()
	}
	var out *OwnerBotExchange
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var enabled bool
		err := tx.QueryRowContext(ctx, `SELECT bot_to_bot_enabled FROM account_bot_controls WHERE user_id = $1`, userID).Scan(&enabled)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && !enabled {
			return ErrBotToBotDisabled
		}
		var fromMode, toMode string
		if err := tx.QueryRowContext(ctx, `SELECT permission_mode FROM owner_bots
			WHERE id = $1 AND owner_user_id = $2 AND archived_at IS NULL AND disabled_at IS NULL`,
			fromBot, userID).Scan(&fromMode); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT permission_mode FROM owner_bots
			WHERE id = $1 AND owner_user_id = $2 AND archived_at IS NULL AND disabled_at IS NULL`,
			toBot, userID).Scan(&toMode); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			return err
		}
		fromJobID := strings.TrimSpace(in.FromJobID)
		if fromJobID != "" {
			var parentJobID, jobBotID string
			err := tx.QueryRowContext(ctx, `SELECT parent_job_id, bot_id FROM owner_bot_jobs
				WHERE id = $1 AND owner_user_id = $2`, fromJobID, userID).Scan(&parentJobID, &jobBotID)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			if err != nil {
				return err
			}
			if jobBotID != fromBot {
				return ErrOwnerSyncForbidden
			}
			if err := ValidateDelegationDepth(kind, parentJobID); err != nil {
				return err
			}
		}
		effectiveMode := EffectiveBotExchangeMode(fromMode, toMode)
		ex, err := scanOwnerBotExchange(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_exchanges (
				id, owner_user_id, kind, from_bot_id, to_bot_id, from_job_id, device_id,
				prompt, state, effective_mode, taint_private, taint_outside, taint_sources,
				question_id, expires_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14, $15)
			RETURNING `+ownerBotExchangeColumns,
			id, userID, kind, fromBot, toBot, fromJobID, strings.TrimSpace(in.DeviceID),
			prompt, state, effectiveMode, in.TaintPrivate, in.TaintOutside, string(taint),
			strings.TrimSpace(in.QuestionID), time.Now().UTC().Add(ttl)))
		if err != nil {
			return err
		}
		out = ex
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotExchange, ID: ex.ID})
	})
	return out, err
}

// ListBotExchanges returns exchanges visible to a Bot (both outgoing from_bot_id and incoming to_bot_id).
func (db *Database) ListBotExchanges(ctx context.Context, userID, botID string, limit int) ([]OwnerBotExchange, error) {
	botID = strings.TrimSpace(botID)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	out := []OwnerBotExchange{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+ownerBotExchangeColumns+`
			FROM owner_bot_exchanges
			WHERE owner_user_id = $1 AND ($2 = '' OR from_bot_id = $2 OR to_bot_id = $2)
			ORDER BY created_at DESC, id DESC LIMIT $3`, userID, botID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			ex, err := scanOwnerBotExchange(rows)
			if err != nil {
				return err
			}
			out = append(out, *ex)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) GetBotExchange(ctx context.Context, userID, exchangeID string) (*OwnerBotExchange, error) {
	exchangeID = strings.TrimSpace(exchangeID)
	if exchangeID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotExchange
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ex, err := scanOwnerBotExchange(tx.QueryRowContext(ctx, `SELECT `+ownerBotExchangeColumns+`
			FROM owner_bot_exchanges WHERE id = $1 AND owner_user_id = $2`, exchangeID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		out = ex
		return err
	})
	return out, err
}

func (db *Database) UpdateBotExchange(ctx context.Context, userID, exchangeID string, in UpdateBotExchangeInput) (*OwnerBotExchange, error) {
	exchangeID = strings.TrimSpace(exchangeID)
	if exchangeID == "" || (in.State != "" && !validExchangeStates[in.State]) {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotExchange
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanOwnerBotExchange(tx.QueryRowContext(ctx, `SELECT `+ownerBotExchangeColumns+`
			FROM owner_bot_exchanges WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, exchangeID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		state := cur.State
		if in.State != "" {
			state = in.State
		}
		toJobID := cur.ToJobID
		if in.ToJobID != nil {
			toJobID = strings.TrimSpace(*in.ToJobID)
		}
		resp := cur.Response
		if in.Response != nil {
			resp = *in.Response
		}
		workSec := cur.WorkingSeconds
		if in.WorkingSeconds != nil && *in.WorkingSeconds >= 0 {
			workSec = *in.WorkingSeconds
		}
		cost := cur.CostCents
		if in.CostCents != nil && *in.CostCents >= 0 {
			cost = *in.CostCents
		}
		qid := cur.QuestionID
		if in.QuestionID != nil {
			qid = strings.TrimSpace(*in.QuestionID)
		}
		tPriv := cur.TaintPrivate
		if in.TaintPrivate != nil {
			tPriv = tPriv || *in.TaintPrivate
		}
		tOut := cur.TaintOutside
		if in.TaintOutside != nil {
			tOut = tOut || *in.TaintOutside
		}
		tSources := []byte(cur.TaintSources)
		if len(bytes.TrimSpace(in.TaintSources)) > 0 {
			var ok bool
			if tSources, ok = normalizeJSONArray(in.TaintSources); !ok {
				return ErrOwnerSyncInvalid
			}
		}
		var finishedArg any = cur.FinishedAt
		if state == "completed" || state == "refused" || state == "expired" || state == "canceled" {
			now := time.Now().UTC()
			finishedArg = &now
		}
		updated, err := scanOwnerBotExchange(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_exchanges
			SET state = $3, to_job_id = $4, response = $5, working_seconds = $6, cost_cents = $7,
				question_id = $8, taint_private = $9, taint_outside = $10, taint_sources = $11::jsonb,
				finished_at = $12
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+ownerBotExchangeColumns,
			exchangeID, userID, state, toJobID, resp, workSec, cost, qid, tPriv, tOut, string(tSources), finishedArg))
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotExchange, ID: exchangeID})
	})
	return out, err
}
