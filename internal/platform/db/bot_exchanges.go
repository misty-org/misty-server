package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/permit"
)

const (
	AccountTopicBotExchange    = "bot_exchange"
	defaultExchangeTTL         = 15 * time.Minute
	defaultDelegateExchangeTTL = 24 * time.Hour
	maxExchangeTTL             = 24 * time.Hour
)

var (
	ErrBotToBotDisabled   = errors.New("bot-to-bot exchanges are disabled for this account")
	ErrBotDelegationDepth = errors.New("bots hand work on two levels deep at most")
	ErrSameBotExchange    = errors.New("a bot cannot exchange with itself")
	ErrExchangeNotOpen    = errors.New("the exchange was stopped, refused, answered or ran out")
)

type OwnerBotExchange struct {
	ID          string `json:"id"`
	OwnerUserID string `json:"owner_user_id"`
	Kind        string `json:"kind"`
	// FromBotID is empty when one of the owner's chats asked. FromJobID says which run it was.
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
	// ByRun holds when a run asks for the change. What waits for its owner's yes, it can only call off.
	ByRun bool
}

const ownerBotExchangeColumns = `id, owner_user_id, kind, COALESCE(from_bot_id, ''), to_bot_id, from_job_id, to_job_id,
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
	if !validBotPermissionMode(toMode) {
		return "ask"
	}
	if validBotPermissionMode(fromMode) && !permit.ParseMode(fromMode).Freer(permit.ParseMode(toMode)) {
		return fromMode
	}
	return toMode
}

// ValidateDelegationDepth keeps Bots to the same two levels as every run. depth is how far down the asking job is.
func ValidateDelegationDepth(kind string, depth int) error {
	if kind == "delegate" && depth >= maxRunDepth {
		return ErrBotDelegationDepth
	}
	return nil
}

// requireAskingChatTx holds while a chat's run, or that of an agent it started, may ask a Bot.
func requireAskingChatTx(ctx context.Context, tx *sql.Tx, userID, runID, kind string) error {
	run, err := ownerRunTx(ctx, tx, userID, runID)
	switch {
	case err != nil:
		return err
	case run.Kind != "agent":
		return ErrOwnerSyncForbidden
	case run.Stopped:
		return ErrRunStopped
	}
	return ValidateDelegationDepth(kind, run.Depth)
}

func (db *Database) CreateBotExchange(ctx context.Context, userID string, in CreateBotExchangeInput) (*OwnerBotExchange, error) {
	kind := strings.TrimSpace(in.Kind)
	fromBot := strings.TrimSpace(in.FromBotID)
	toBot := strings.TrimSpace(in.ToBotID)
	prompt := strings.TrimSpace(in.Prompt)
	fromJobID := strings.TrimSpace(in.FromJobID)
	if (kind != "ask" && kind != "delegate") || (fromBot == "" && fromJobID == "") || toBot == "" || prompt == "" {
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
		if kind == "delegate" {
			ttl = defaultDelegateExchangeTTL
		} else {
			ttl = defaultExchangeTTL
		}
	}
	ttl = min(ttl, maxExchangeTTL)
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "bxch_" + uuid.NewString()
	}
	var out *OwnerBotExchange
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		// The same lock as a stop, so a run that is being stopped asks for nothing more.
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		var enabled bool
		err := tx.QueryRowContext(ctx, `SELECT bot_to_bot_enabled FROM account_controls WHERE user_id = $1`, userID).Scan(&enabled)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && !enabled {
			return ErrBotToBotDisabled
		}
		var fromMode, toMode string
		if fromBot == "" {
			err = requireAskingChatTx(ctx, tx, userID, fromJobID, kind)
		} else {
			err = tx.QueryRowContext(ctx, `SELECT permission_mode FROM owner_bots
				WHERE id = $1 AND owner_user_id = $2 AND archived_at IS NULL AND disabled_at IS NULL`,
				fromBot, userID).Scan(&fromMode)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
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
		if fromBot != "" && fromJobID != "" {
			var jobBotID string
			var depth int
			var stopped bool
			err := tx.QueryRowContext(ctx, `WITH RECURSIVE up(id, parent, depth) AS (
					SELECT id, parent_job_id, 0 FROM owner_bot_jobs WHERE id = $1 AND owner_user_id = $2
					UNION ALL SELECT j.id, j.parent_job_id, up.depth + 1 FROM owner_bot_jobs j
						JOIN up ON j.id = up.parent WHERE j.owner_user_id = $2 AND up.depth < 5)
				SELECT j.bot_id, GREATEST((SELECT max(depth) FROM up), COALESCE((SELECT r.depth FROM owner_runs r WHERE r.id = j.id), 0)),
					j.state = 'stopped' OR EXISTS (SELECT 1 FROM owner_runs r WHERE r.id = j.id AND r.stopped_at IS NOT NULL)
				FROM owner_bot_jobs j WHERE j.id = $1 AND j.owner_user_id = $2`, fromJobID, userID).Scan(&jobBotID, &depth, &stopped)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			if err != nil {
				return err
			}
			if jobBotID != fromBot {
				return ErrOwnerSyncForbidden
			}
			if stopped {
				return ErrRunStopped
			}
			if err := ValidateDelegationDepth(kind, depth); err != nil {
				return err
			}
		}
		effectiveMode := EffectiveBotExchangeMode(fromMode, toMode)
		ex, err := scanOwnerBotExchange(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_exchanges (
				id, owner_user_id, kind, from_bot_id, to_bot_id, from_job_id, device_id,
				prompt, state, effective_mode, taint_private, taint_outside, taint_sources,
				question_id, expires_at
			) VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14, $15)
			RETURNING `+ownerBotExchangeColumns,
			id, userID, kind, fromBot, toBot, fromJobID, strings.TrimSpace(in.DeviceID),
			prompt, state, effectiveMode, in.TaintPrivate, in.TaintOutside, string(taint),
			strings.TrimSpace(in.QuestionID), time.Now().UTC().Add(ttl)))
		if isUniqueViolation(err) {
			return ErrOwnerSyncConflict
		}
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
	spaces, family := runWorkArgs(ctx)
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ids := []string{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			ex, err := scanOwnerBotExchange(rows)
			if err != nil {
				return err
			}
			out, ids = append(out, *ex), append(ids, ex.FromJobID, ex.ToJobID)
			return nil
		}, `SELECT `+ownerBotExchangeColumns+`
			FROM owner_bot_exchanges
			WHERE owner_user_id = $1 AND ($2 = '' OR from_bot_id = $2 OR to_bot_id = $2)`+
			workOfRun.ownWorkSQL("owner_bot_exchanges.from_job_id", "$4", "$5")+workOfRun.ownWorkSQL("owner_bot_exchanges.to_job_id", "$4", "$5")+`
			ORDER BY created_at DESC, id DESC LIMIT $3`, userID, botID, limit, spaces, family); err != nil {
			return err
		}
		return noteRunWorkTx(ctx, tx, workOfRun, ids)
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
		if err != nil {
			return err
		}
		out = ex
		return runSeesWorkTx(ctx, tx, workOfRun, ex.FromJobID, ex.ToJobID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
