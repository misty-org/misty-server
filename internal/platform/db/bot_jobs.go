package db

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	AccountTopicBotJob = "bot_job"
	maxBotJobListLimit = 200
)

var (
	ErrDailyLimitExceeded = errors.New("daily bot usage limit exceeded")
	ErrBotJobNotActive    = errors.New("bot job is no longer active")
)

var validBotJobOrigins = map[string]bool{
	"user": true, "automation": true, "bot": true, "mention": true,
}

type OwnerBotJob struct {
	ID                string          `json:"id"`
	OwnerUserID       string          `json:"owner_user_id"`
	BotID             string          `json:"bot_id"`
	SessionID         string          `json:"session_id"`
	DeviceID          string          `json:"device_id"`
	QueueEntryID      string          `json:"queue_entry_id,omitempty"`
	State             string          `json:"state"`
	CardVersion       int64           `json:"card_version"`
	Title             string          `json:"title"`
	PlanJSON          json.RawMessage `json:"plan_json"`
	DoneWhenJSON      json.RawMessage `json:"done_when_json"`
	ReportJSON        json.RawMessage `json:"report_json"`
	RecordedFactsJSON json.RawMessage `json:"recorded_facts_json"`
	TaintPrivate      bool            `json:"taint_private"`
	TaintOutside      bool            `json:"taint_outside"`
	TaintSources      json.RawMessage `json:"taint_sources"`
	WorkingSeconds    int             `json:"working_seconds"`
	CostCents         int             `json:"cost_cents"`
	StuckTurns        int             `json:"stuck_turns"`
	ParentJobID       string          `json:"parent_job_id,omitempty"`
	OriginKind        string          `json:"origin_kind"`
	OriginBotID       string          `json:"origin_bot_id,omitempty"`
	StopReason        string          `json:"stop_reason,omitempty"`
	StartedAt         *time.Time      `json:"started_at,omitempty"`
	LastHeartbeatAt   *time.Time      `json:"last_heartbeat_at,omitempty"`
	FinishedAt        *time.Time      `json:"finished_at,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

type CreateBotJobInput struct {
	ID           string
	BotID        string
	SessionID    string
	DeviceID     string
	QueueEntryID string
	State        string
	CardVersion  int64
	Title        string
	PlanJSON     json.RawMessage
	DoneWhenJSON json.RawMessage
	ParentJobID  string
	OriginKind   string
	OriginBotID  string
}

type UpdateBotJobProgressInput struct {
	State             string
	Title             *string
	PlanJSON          json.RawMessage
	DoneWhenJSON      json.RawMessage
	RecordedFactsJSON json.RawMessage
	StuckTurns        *int
	WorkingSeconds    *int
	CostCents         *int
	TaintPrivate      *bool
	TaintOutside      *bool
	TaintSources      json.RawMessage
}

type CompleteBotJobInput struct {
	State             string
	ReportJSON        json.RawMessage
	RecordedFactsJSON json.RawMessage
	WorkingSeconds    int
	CostCents         int
	StopReason        string
	TaintPrivate      bool
	TaintOutside      bool
	TaintSources      json.RawMessage
}

const ownerBotJobColumns = `id, owner_user_id, bot_id, session_id, device_id, queue_entry_id,
	state, card_version, title, plan_json, done_when_json, report_json, recorded_facts_json,
	taint_private, taint_outside, taint_sources, working_seconds, cost_cents, stuck_turns,
	parent_job_id, origin_kind, origin_bot_id, stop_reason,
	started_at, last_heartbeat_at, finished_at, created_at, updated_at`

func scanOwnerBotJob(scanner interface{ Scan(...any) error }) (*OwnerBotJob, error) {
	var (
		j                          OwnerBotJob
		plan, done, report, facts  []byte
		taintSources               []byte
		started, heartbeat, finish sql.NullTime
	)
	if err := scanner.Scan(
		&j.ID, &j.OwnerUserID, &j.BotID, &j.SessionID, &j.DeviceID, &j.QueueEntryID,
		&j.State, &j.CardVersion, &j.Title, &plan, &done, &report, &facts,
		&j.TaintPrivate, &j.TaintOutside, &taintSources, &j.WorkingSeconds, &j.CostCents, &j.StuckTurns,
		&j.ParentJobID, &j.OriginKind, &j.OriginBotID, &j.StopReason,
		&started, &heartbeat, &finish, &j.CreatedAt, &j.UpdatedAt,
	); err != nil {
		return nil, err
	}
	j.PlanJSON = json.RawMessage(plan)
	j.DoneWhenJSON = json.RawMessage(done)
	j.ReportJSON = json.RawMessage(report)
	j.RecordedFactsJSON = json.RawMessage(facts)
	j.TaintSources = json.RawMessage(taintSources)
	if started.Valid {
		t := started.Time
		j.StartedAt = &t
	}
	if heartbeat.Valid {
		t := heartbeat.Time
		j.LastHeartbeatAt = &t
	}
	if finish.Valid {
		t := finish.Time
		j.FinishedAt = &t
	}
	return &j, nil
}

func normalizeJSONArray(raw json.RawMessage) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte(`[]`), true
	}
	if !bytes.HasPrefix(trimmed, []byte("[")) || !json.Valid(trimmed) {
		return nil, false
	}
	return trimmed, true
}

// moreSources adds what else was read to a list of sources. Nothing on it is ever taken off, since what an agent has read
// it cannot unread.
func moreSources(known, more json.RawMessage) ([]byte, bool) {
	all, added := []any{}, []any{}
	if len(bytes.TrimSpace(more)) > 0 && json.Unmarshal(more, &added) != nil {
		return nil, false
	}
	if len(known) > 0 && json.Unmarshal(known, &all) != nil {
		return nil, false
	}
	seen, merged := map[string]bool{}, []json.RawMessage{}
	for _, source := range append(all, added...) {
		text, err := json.Marshal(source)
		if err != nil {
			return nil, false
		}
		if !seen[string(text)] {
			seen[string(text)], merged = true, append(merged, text)
		}
	}
	out, err := json.Marshal(merged)
	return out, err == nil
}

func normalizeJSONObject(raw json.RawMessage) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte(`{}`), true
	}
	if !bytes.HasPrefix(trimmed, []byte("{")) || !json.Valid(trimmed) {
		return nil, false
	}
	return trimmed, true
}

// botCanRunTx holds when a Bot may work on a computer: it is the owner's, it is turned on, and it lives there.
func botCanRunTx(ctx context.Context, tx *sql.Tx, userID, botID, deviceID string) (int64, error) {
	var owner, computer string
	var cardVersion int64
	var requiresReconfirm bool
	var archivedAt, disabledAt sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT owner_user_id, COALESCE(default_device_id, ''), card_version, requires_reconfirm, archived_at, disabled_at
		FROM owner_bots WHERE id = $1`, botID).Scan(&owner, &computer, &cardVersion, &requiresReconfirm, &archivedAt, &disabledAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrOwnerSyncNotFound
	}
	if err != nil {
		return 0, err
	}
	if owner != userID {
		return 0, ErrOwnerSyncForbidden
	}
	if archivedAt.Valid || disabledAt.Valid {
		return 0, ErrBotDisabled
	}
	if requiresReconfirm {
		return 0, ErrBotRequiresReconfirm
	}
	var globalReconfirm bool
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(bots_require_reconfirm, false)
		FROM account_bot_controls WHERE user_id = $1`, userID).Scan(&globalReconfirm); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if globalReconfirm {
		return 0, ErrBotRequiresReconfirm
	}
	if computer != "" && computer != strings.TrimSpace(deviceID) {
		return 0, ErrWrongComputer
	}
	return cardVersion, nil
}

func (db *Database) CreateBotJob(ctx context.Context, userID string, in CreateBotJobInput) (*OwnerBotJob, error) {
	botID := strings.TrimSpace(in.BotID)
	sessionID := strings.TrimSpace(in.SessionID)
	deviceID := strings.TrimSpace(in.DeviceID)
	if botID == "" || sessionID == "" || deviceID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = "running"
	}
	if state != "queued" && state != "running" {
		return nil, ErrOwnerSyncInvalid
	}
	origin := strings.TrimSpace(in.OriginKind)
	if origin == "" {
		origin = "user"
	}
	if !validBotJobOrigins[origin] {
		return nil, ErrOwnerSyncInvalid
	}
	planBytes, okP := normalizeJSONArray(in.PlanJSON)
	doneBytes, okD := normalizeJSONArray(in.DoneWhenJSON)
	if !okP || !okD {
		return nil, ErrOwnerSyncInvalid
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "bjob_" + uuid.NewString()
	}
	if len(id) > 128 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotJob
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		curCardVersion, err := botCanRunTx(ctx, tx, userID, botID, deviceID)
		if err != nil {
			return err
		}
		parentJobID, err := parentJobTx(ctx, tx, userID, id, in)
		if err != nil {
			return err
		}
		headroom, err := checkDailyHeadroomTx(ctx, tx, userID, botID, utcDayKey(time.Now()))
		if err != nil {
			return err
		}
		if headroom.Exceeded {
			return ErrDailyLimitExceeded
		}
		// What another Bot asked for is told in that Bot's conversation.
		if origin != "bot" {
			if err := ensureBotConversationTx(ctx, tx, userID, botID, sessionID, in.Title); err != nil {
				return err
			}
		}
		cardVer := in.CardVersion
		if cardVer <= 0 {
			cardVer = curCardVersion
		}
		var startedAt any
		if state == "running" {
			startedAt = time.Now().UTC()
		}
		job, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_jobs (
				id, owner_user_id, bot_id, session_id, device_id, queue_entry_id,
				state, card_version, title, plan_json, done_when_json,
				parent_job_id, origin_kind, origin_bot_id, started_at, last_heartbeat_at
			) VALUES (
				$1, $2, $3, $4, $5, $6,
				$7, $8, $9, $10::jsonb, $11::jsonb,
				$12, $13, $14, $15, now()
			) RETURNING `+ownerBotJobColumns,
			id, userID, botID, sessionID, deviceID, strings.TrimSpace(in.QueueEntryID),
			state, cardVer, strings.TrimSpace(in.Title), string(planBytes), string(doneBytes),
			parentJobID, origin, strings.TrimSpace(in.OriginBotID), startedAt))
		if isUniqueViolation(err) {
			return ErrOwnerSyncConflict
		}
		if err != nil {
			return err
		}
		out = job
		return tellJobStateTx(ctx, tx, userID, job.ID)
	})
	return out, err
}

// parentJobTx is the job a new one was asked for by. What another Bot asked for says so itself, and one that was stopped
// meanwhile isn't started anymore.
func parentJobTx(ctx context.Context, tx *sql.Tx, userID, jobID string, in CreateBotJobInput) (string, error) {
	asked := strings.TrimSpace(in.ParentJobID)
	exchangeID, err := exchangeOfJobTx(ctx, tx, userID, jobID, strings.TrimSpace(in.QueueEntryID))
	if err != nil || exchangeID == "" {
		return asked, err
	}
	exchange, err := exchangeTx(ctx, tx, userID, exchangeID)
	if errors.Is(err, ErrOwnerSyncNotFound) {
		return asked, nil
	}
	if err != nil {
		return "", err
	}
	if exchange.ToBotID != strings.TrimSpace(in.BotID) {
		return "", ErrOwnerSyncForbidden
	}
	if exchange.State != "queued" && exchange.State != "running" {
		return "", ErrExchangeNotOpen
	}
	return cmp.Or(exchange.FromJobID, asked), nil
}

func (db *Database) GetBotJob(ctx context.Context, userID, jobID string) (*OwnerBotJob, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotJob
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		job, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `SELECT `+ownerBotJobColumns+`
			FROM owner_bot_jobs WHERE id = $1 AND owner_user_id = $2`, jobID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		out = job
		return runSeesWorkTx(ctx, tx, workOfRun, jobID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) ListBotJobsByBot(ctx context.Context, userID, botID string, limit int) ([]OwnerBotJob, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	if limit <= 0 || limit > maxBotJobListLimit {
		limit = 50
	}
	out := []OwnerBotJob{}
	spaces, family := runWorkArgs(ctx)
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ids := []string{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			j, err := scanOwnerBotJob(rows)
			if err != nil {
				return err
			}
			out, ids = append(out, *j), append(ids, j.ID)
			return nil
		}, `SELECT `+ownerBotJobColumns+`
			FROM owner_bot_jobs WHERE owner_user_id = $1 AND bot_id = $2`+workOfRun.ownWorkSQL("owner_bot_jobs.id", "$4", "$5")+`
			ORDER BY created_at DESC, id DESC LIMIT $3`, userID, botID, limit, spaces, family); err != nil {
			return err
		}
		return noteRunWorkTx(ctx, tx, workOfRun, ids)
	})
	return out, err
}
