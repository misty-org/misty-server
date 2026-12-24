package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	maxOwnerPageBodyBytes = 256 << 10
	AccountTopicOwnerPage = "owner_page"
)

var (
	dayKeyPattern    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	validPageOrigins = map[string]bool{"you": true, "agent": true, "website": true, "teammate": true}
)

type BotDailyUsage struct {
	OwnerUserID    string    `json:"owner_user_id"`
	BotID          string    `json:"bot_id"`
	DayKey         string    `json:"day_key"`
	WorkingSeconds int       `json:"working_seconds"`
	CostCents      int       `json:"cost_cents"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type DailyHeadroom struct {
	DayKey                string `json:"day_key"`
	BotWorkingSeconds     int    `json:"bot_working_seconds"`
	BotLimitSeconds       int    `json:"bot_limit_seconds"`
	BotCostCents          int    `json:"bot_cost_cents"`
	BotLimitCostCents     int    `json:"bot_limit_cost_cents"`
	AccountWorkingSeconds int    `json:"account_working_seconds"`
	GlobalLimitSeconds    int    `json:"global_limit_seconds"`
	RemainingSeconds      int    `json:"remaining_seconds"`
	RemainingCostCents    int    `json:"remaining_cost_cents"`
	Exceeded              bool   `json:"exceeded"`
	Reason                string `json:"reason,omitempty"`
}

func utcDayKey(at time.Time) string {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return at.UTC().Format("2006-01-02")
}

func (db *Database) GetDailyUsage(ctx context.Context, userID, botID, dayKey string) (BotDailyUsage, error) {
	botID = strings.TrimSpace(botID)
	if dayKey == "" {
		dayKey = utcDayKey(time.Now())
	}
	if botID == "" || !dayKeyPattern.MatchString(dayKey) {
		return BotDailyUsage{}, ErrOwnerSyncInvalid
	}
	out := BotDailyUsage{OwnerUserID: userID, BotID: botID, DayKey: dayKey}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT working_seconds, cost_cents, updated_at
			FROM owner_bot_usage_daily WHERE owner_user_id = $1 AND bot_id = $2 AND day_key = $3`,
			userID, botID, dayKey).Scan(&out.WorkingSeconds, &out.CostCents, &out.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return out, err
}

func addDailyUsageTx(ctx context.Context, tx *sql.Tx, userID, botID, dayKey string, addSec, addCost int) (BotDailyUsage, error) {
	var out BotDailyUsage
	err := tx.QueryRowContext(ctx, `
		INSERT INTO owner_bot_usage_daily (owner_user_id, bot_id, day_key, working_seconds, cost_cents)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (owner_user_id, bot_id, day_key) DO UPDATE SET
			working_seconds = owner_bot_usage_daily.working_seconds + EXCLUDED.working_seconds,
			cost_cents = owner_bot_usage_daily.cost_cents + EXCLUDED.cost_cents,
			updated_at = now()
		RETURNING owner_user_id, bot_id, day_key, working_seconds, cost_cents, updated_at
	`, userID, botID, dayKey, addSec, addCost).Scan(
		&out.OwnerUserID, &out.BotID, &out.DayKey, &out.WorkingSeconds, &out.CostCents, &out.UpdatedAt)
	return out, err
}

func (db *Database) AddDailyUsage(ctx context.Context, userID, botID, dayKey string, addSeconds, addCostCents int) (BotDailyUsage, error) {
	botID = strings.TrimSpace(botID)
	if dayKey == "" {
		dayKey = utcDayKey(time.Now())
	}
	if botID == "" || !dayKeyPattern.MatchString(dayKey) || addSeconds < 0 || addCostCents < 0 {
		return BotDailyUsage{}, ErrOwnerSyncInvalid
	}
	var out BotDailyUsage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = addDailyUsageTx(ctx, tx, userID, botID, dayKey, addSeconds, addCostCents)
		return err
	})
	return out, err
}

func checkDailyHeadroomTx(ctx context.Context, tx *sql.Tx, userID, botID, dayKey string) (DailyHeadroom, error) {
	var dailyMin, dailyUSD int
	err := tx.QueryRowContext(ctx, `SELECT daily_minutes_limit, daily_usd_limit_cents
		FROM owner_bots WHERE id = $1 AND owner_user_id = $2`, botID, userID).Scan(&dailyMin, &dailyUSD)
	if errors.Is(err, sql.ErrNoRows) {
		return DailyHeadroom{}, ErrOwnerSyncNotFound
	}
	if err != nil {
		return DailyHeadroom{}, err
	}
	var globalMin int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(global_daily_minutes_limit, 0)
		FROM account_bot_controls WHERE user_id = $1`, userID).Scan(&globalMin); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DailyHeadroom{}, err
	}
	var botSec, botCost int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(working_seconds, 0), COALESCE(cost_cents, 0)
		FROM owner_bot_usage_daily WHERE owner_user_id = $1 AND bot_id = $2 AND day_key = $3`,
		userID, botID, dayKey).Scan(&botSec, &botCost); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return DailyHeadroom{}, err
	}
	var acctSec int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(working_seconds), 0)
		FROM owner_bot_usage_daily WHERE owner_user_id = $1 AND day_key = $2`,
		userID, dayKey).Scan(&acctSec); err != nil {
		return DailyHeadroom{}, err
	}
	botLimitSec := dailyMin * 60
	globalLimitSec := globalMin * 60
	remSec := max(0, botLimitSec-botSec)
	if globalLimitSec > 0 {
		remSec = min(remSec, max(0, globalLimitSec-acctSec))
	}
	remCost := max(0, dailyUSD-botCost)
	h := DailyHeadroom{
		DayKey: dayKey, BotWorkingSeconds: botSec, BotLimitSeconds: botLimitSec,
		BotCostCents: botCost, BotLimitCostCents: dailyUSD,
		AccountWorkingSeconds: acctSec, GlobalLimitSeconds: globalLimitSec,
		RemainingSeconds: remSec, RemainingCostCents: remCost,
	}
	switch {
	case botSec >= botLimitSec:
		h.Exceeded, h.Reason = true, "bot_minutes_limit"
	case dailyUSD > 0 && botCost >= dailyUSD:
		h.Exceeded, h.Reason = true, "bot_usd_limit"
	case globalLimitSec > 0 && acctSec >= globalLimitSec:
		h.Exceeded, h.Reason = true, "global_minutes_limit"
	}
	return h, nil
}

func (db *Database) CheckDailyHeadroom(ctx context.Context, userID, botID, dayKey string) (DailyHeadroom, error) {
	botID = strings.TrimSpace(botID)
	if dayKey == "" {
		dayKey = utcDayKey(time.Now())
	}
	if botID == "" || !dayKeyPattern.MatchString(dayKey) {
		return DailyHeadroom{}, ErrOwnerSyncInvalid
	}
	var out DailyHeadroom
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = checkDailyHeadroomTx(ctx, tx, userID, botID, dayKey)
		return err
	})
	return out, err
}

// --- Private Owner Pages ---

type OwnerPage struct {
	ID                  string          `json:"id"`
	OwnerUserID         string          `json:"owner_user_id"`
	BotID               string          `json:"bot_id,omitempty"`
	JobID               string          `json:"job_id,omitempty"`
	Title               string          `json:"title"`
	Body                string          `json:"body"`
	SourcesJSON         json.RawMessage `json:"sources_json"`
	NotCheckedJSON      json.RawMessage `json:"not_checked_json"`
	Origin              string          `json:"origin"`
	SourceDetail        string          `json:"source_detail,omitempty"`
	TaintPrivate        bool            `json:"taint_private"`
	TaintOutside        bool            `json:"taint_outside"`
	PublishedArtifactID string          `json:"published_artifact_id,omitempty"`
	PublishedSpaceID    string          `json:"published_space_id,omitempty"`
	Revision            int64           `json:"revision"`
	TrashedAt           *time.Time      `json:"trashed_at,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
	UpdatedAt           time.Time       `json:"updated_at"`
}

type CreateOwnerPageInput struct {
	ID              string
	BotID           string
	JobID           string
	CalendarEventID string
	IsBot           bool
	Title           string
	Body            string
	SourcesJSON     json.RawMessage
	NotCheckedJSON  json.RawMessage
	Origin          string
	SourceDetail    string
	TaintPrivate    bool
	TaintOutside    bool
}

type UpdateOwnerPageInput struct {
	Title            *string
	Body             *string
	SourcesJSON      json.RawMessage
	NotCheckedJSON   json.RawMessage
	ExpectedRevision int64
}

const ownerPageColumns = `id, owner_user_id, bot_id, job_id, title, body, sources_json, not_checked_json,
	origin, source_detail, taint_private, taint_outside, published_artifact_id, published_space_id,
	revision, trashed_at, created_at, updated_at`

func scanOwnerPage(scanner interface{ Scan(...any) error }) (*OwnerPage, error) {
	var (
		p       OwnerPage
		sources []byte
		notChk  []byte
		trashed sql.NullTime
	)
	if err := scanner.Scan(
		&p.ID, &p.OwnerUserID, &p.BotID, &p.JobID, &p.Title, &p.Body, &sources, &notChk,
		&p.Origin, &p.SourceDetail, &p.TaintPrivate, &p.TaintOutside, &p.PublishedArtifactID, &p.PublishedSpaceID,
		&p.Revision, &trashed, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, err
	}
	p.SourcesJSON = json.RawMessage(sources)
	p.NotCheckedJSON = json.RawMessage(notChk)
	if trashed.Valid {
		t := trashed.Time
		p.TrashedAt = &t
	}
	return &p, nil
}

func (db *Database) CreatePage(ctx context.Context, userID string, in CreateOwnerPageInput) (*OwnerPage, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" || len(title) > 256 || len(in.Body) > maxOwnerPageBodyBytes {
		return nil, ErrOwnerSyncInvalid
	}
	origin := strings.TrimSpace(in.Origin)
	if origin == "" {
		origin = "agent"
	}
	if !validPageOrigins[origin] {
		return nil, ErrOwnerSyncInvalid
	}
	sources, okS := normalizeJSONArray(in.SourcesJSON)
	notChk, okN := normalizeJSONArray(in.NotCheckedJSON)
	if !okS || !okN {
		return nil, ErrOwnerSyncInvalid
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "page_" + uuid.NewString()
	}
	var out *OwnerPage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		p, err := scanOwnerPage(tx.QueryRowContext(ctx, `
			INSERT INTO owner_pages (
				id, owner_user_id, bot_id, job_id, title, body, sources_json, not_checked_json,
				origin, source_detail, taint_private, taint_outside
			) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9, $10, $11, $12)
			RETURNING `+ownerPageColumns,
			id, userID, strings.TrimSpace(in.BotID), strings.TrimSpace(in.JobID), title, in.Body,
			string(sources), string(notChk), origin, strings.TrimSpace(in.SourceDetail),
			in.TaintPrivate, in.TaintOutside))
		if err != nil {
			return err
		}
		if calID := strings.TrimSpace(in.CalendarEventID); calID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE owner_calendar_events
				SET attached_page_id = $3, revision = revision + 1, updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND trashed_at IS NULL
				  AND ($4 = false OR attached_page_id = '' OR (created_by_kind = 'bot' AND created_by_bot_id = $5 AND owner_touched_at IS NULL))
			`, calID, userID, p.ID, in.IsBot, strings.TrimSpace(in.BotID)); err != nil {
				return err
			}
		}
		out = p
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicOwnerPage, ID: p.ID})
	})
	return out, err
}

func (db *Database) GetPage(ctx context.Context, userID, pageID string) (*OwnerPage, error) {
	pageID = strings.TrimSpace(pageID)
	if pageID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerPage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		p, err := scanOwnerPage(tx.QueryRowContext(ctx, `SELECT `+ownerPageColumns+`
			FROM owner_pages WHERE id = $1 AND owner_user_id = $2`, pageID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		out = p
		return err
	})
	return out, err
}

func (db *Database) ListPages(ctx context.Context, userID, botID string, includeTrashed bool) ([]OwnerPage, error) {
	botID = strings.TrimSpace(botID)
	out := []OwnerPage{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+ownerPageColumns+`
			FROM owner_pages
			WHERE owner_user_id = $1 AND ($2 = '' OR bot_id = $2) AND ($3 = true OR trashed_at IS NULL)
			ORDER BY updated_at DESC, id ASC`, userID, botID, includeTrashed)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := scanOwnerPage(rows)
			if err != nil {
				return err
			}
			out = append(out, *p)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpdatePage(ctx context.Context, userID, pageID string, in UpdateOwnerPageInput) (*OwnerPage, error) {
	pageID = strings.TrimSpace(pageID)
	if pageID == "" || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerPage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanOwnerPage(tx.QueryRowContext(ctx, `SELECT `+ownerPageColumns+`
			FROM owner_pages WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, pageID, userID))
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
		title, body := cur.Title, cur.Body
		if in.Title != nil {
			title = strings.TrimSpace(*in.Title)
		}
		if in.Body != nil {
			body = *in.Body
		}
		if title == "" || len(title) > 256 || len(body) > maxOwnerPageBodyBytes {
			return ErrOwnerSyncInvalid
		}
		sources := []byte(cur.SourcesJSON)
		if len(bytes.TrimSpace(in.SourcesJSON)) > 0 {
			var ok bool
			if sources, ok = normalizeJSONArray(in.SourcesJSON); !ok {
				return ErrOwnerSyncInvalid
			}
		}
		notChk := []byte(cur.NotCheckedJSON)
		if len(bytes.TrimSpace(in.NotCheckedJSON)) > 0 {
			var ok bool
			if notChk, ok = normalizeJSONArray(in.NotCheckedJSON); !ok {
				return ErrOwnerSyncInvalid
			}
		}
		updated, err := scanOwnerPage(tx.QueryRowContext(ctx, `
			UPDATE owner_pages
			SET title = $3, body = $4, sources_json = $5::jsonb, not_checked_json = $6::jsonb,
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND revision = $7
			RETURNING `+ownerPageColumns, pageID, userID, title, body, string(sources), string(notChk), cur.Revision))
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicOwnerPage, ID: pageID})
	})
	return out, err
}

func (db *Database) TrashPage(ctx context.Context, userID, pageID string) error {
	pageID = strings.TrimSpace(pageID)
	if pageID == "" {
		return ErrOwnerSyncInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE owner_pages SET trashed_at = COALESCE(trashed_at, now()),
			revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2`, pageID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrOwnerSyncNotFound
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicOwnerPage, ID: pageID})
	})
}

func (db *Database) RestorePage(ctx context.Context, userID, pageID string) (*OwnerPage, error) {
	pageID = strings.TrimSpace(pageID)
	if pageID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerPage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		p, err := scanOwnerPage(tx.QueryRowContext(ctx, `
			UPDATE owner_pages
			SET trashed_at = NULL, revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+ownerPageColumns, pageID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		out = p
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicOwnerPage, ID: pageID})
	})
	return out, err
}

func (db *Database) MarkPagePublishedToLibrary(ctx context.Context, userID, pageID, spaceID, artifactID string) (*OwnerPage, error) {
	pageID, spaceID, artifactID = strings.TrimSpace(pageID), strings.TrimSpace(spaceID), strings.TrimSpace(artifactID)
	if pageID == "" || spaceID == "" || artifactID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerPage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		updated, err := scanOwnerPage(tx.QueryRowContext(ctx, `
			UPDATE owner_pages
			SET published_space_id = $3, published_artifact_id = $4, revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND trashed_at IS NULL
			RETURNING `+ownerPageColumns, pageID, userID, spaceID, artifactID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicOwnerPage, ID: pageID})
	})
	return out, err
}
