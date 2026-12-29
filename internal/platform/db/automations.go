package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	MaxActiveAutomationsPerBot    = 20
	AutoDisableFailureThreshold   = 5
	AutomationSoftDeleteRetention = 30 * 24 * time.Hour
	maxAutomationScriptBytes      = 32 << 10
	maxAutomationStdoutBytes      = 16 << 10
	maxAutomationsShown           = 1000
	AccountTopicAutomation        = "bot_automation"
)

var (
	ErrAutomationLimit           = errors.New("maximum 20 active automations per bot")
	ErrAutomationAlreadyClaimed  = errors.New("automation scheduled run already claimed")
	ErrAutomationWrongDevice     = errors.New("automation belongs to another device")
	ErrAutomationDisabled        = errors.New("automation is disabled")
	ErrAutomationScriptUnapprove = errors.New("automation script requires owner device approval")
	ErrNotYoursToRestore         = errors.New("an agent can only restore what it deleted itself")
)

var validAutoRunStates = map[string]bool{
	"running": true, "quiet": true, "woke_bot": true, "completed": true, "failed": true, "skipped": true,
}

type BotAutomation struct {
	ID                       string          `json:"id"`
	OwnerUserID              string          `json:"owner_user_id"`
	BotID                    string          `json:"bot_id"`
	DeviceID                 string          `json:"device_id"`
	Name                     string          `json:"name"`
	CronExpr                 string          `json:"cron_expr"`
	Timezone                 string          `json:"timezone"`
	Enabled                  bool            `json:"enabled"`
	Prompt                   string          `json:"instructions,omitempty"`
	ScriptText               string          `json:"script_text,omitempty"`
	ScriptToolsJSON          json.RawMessage `json:"script_tools_json"`
	ScriptSHA256             string          `json:"script_sha256,omitempty"`
	ScriptApprovedSHA256     string          `json:"script_approved_sha256,omitempty"`
	ScriptApprovedByDeviceID string          `json:"script_approved_by_device_id,omitempty"`
	ScriptApprovalSig        string          `json:"script_approval_sig,omitempty"`
	PendingScriptText        string          `json:"pending_script_text,omitempty"`
	PendingScriptSHA256      string          `json:"pending_script_sha256,omitempty"`
	// PendingScriptToolsJSON are the tools that come with a Bot's edit of the script. Approving it takes both.
	PendingScriptToolsJSON json.RawMessage `json:"pending_script_tools_json,omitempty"`
	TimeLimitSeconds       int             `json:"time_limit_seconds"`
	CreatorKind            string          `json:"creator_kind"`
	CardVersion            int64           `json:"card_version"`
	LastClaimedTime        *time.Time      `json:"last_claimed_time,omitempty"`
	NextRunAt              *time.Time      `json:"next_run_at,omitempty"`
	LateAfter              *time.Time      `json:"late_after,omitempty"`
	LateNotifiedAt         *time.Time      `json:"late_notified_at,omitempty"`
	LastRunAt              *time.Time      `json:"last_run_at,omitempty"`
	LastResult             string          `json:"last_result,omitempty"`
	ConsecutiveFailures    int             `json:"consecutive_failures"`
	WatchSnapshotHash      string          `json:"watch_snapshot_hash,omitempty"`
	WatchSnapshotText      string          `json:"watch_snapshot_text,omitempty"`
	QuietStreak            int             `json:"quiet_streak"`
	Revision               int64           `json:"revision"`
	DeletedAt              *time.Time      `json:"deleted_at,omitempty"`
	CreatedAt              time.Time       `json:"created_at"`
	UpdatedAt              time.Time       `json:"updated_at"`
	// Carried is what the run behind this had read. A person's own edit clears it.
	Carried AutomationCarried `json:"carried"`
	// RunRequestedAt is set while someone's "Run now" waits for the Bot's computer to claim it.
	RunRequestedAt *time.Time `json:"run_requested_at,omitempty"`

	carried   []carriedSource
	deletedBy string
}

type BotAutomationRun struct {
	ID            string     `json:"id"`
	OwnerUserID   string     `json:"owner_user_id"`
	AutomationID  string     `json:"automation_id"`
	BotID         string     `json:"bot_id"`
	DeviceID      string     `json:"device_id"`
	ScheduledFor  time.Time  `json:"scheduled_for"`
	JobID         string     `json:"job_id,omitempty"`
	State         string     `json:"state"`
	MissedCount   int        `json:"missed_count"`
	StdoutExcerpt string     `json:"stdout_excerpt,omitempty"`
	ErrorText     string     `json:"error_text,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	// Carried comes with a run that was just claimed, for the run that does it to start with.
	Carried *AutomationCarried `json:"carried,omitempty"`
}

type CreateBotAutomationInput struct {
	ID                string
	BotID             string
	DeviceID          string
	Name              string
	CronExpr          string
	Timezone          string
	Enabled           *bool
	Prompt            string
	ScriptText        string
	ScriptToolsJSON   json.RawMessage
	ScriptApprovalSig string
	ApprovedDeviceID  string
	TimeLimitSeconds  int
	CreatorKind       string // "owner" or "bot"
	NextRunAt         *time.Time
	LateAfter         *time.Time
}

type UpdateBotAutomationInput struct {
	DeviceID          *string
	Name              *string
	CronExpr          *string
	Timezone          *string
	Enabled           *bool
	Prompt            *string
	ScriptText        *string
	ScriptToolsJSON   json.RawMessage
	ScriptApprovalSig string
	ApprovedDeviceID  string
	TimeLimitSeconds  *int
	NextRunAt         *time.Time
	LateAfter         *time.Time
	ExpectedRevision  int64
	ActorKind         string // "owner" or "bot"
}

type AutomationRunResultInput struct {
	State             string
	JobID             string
	ExpectedBotID     string
	StdoutExcerpt     string
	ErrorText         string
	NextRunAt         *time.Time
	LateAfter         *time.Time
	WatchSnapshotHash *string
	WatchSnapshotText *string
}

type AutomationRunOutcome struct {
	Run          BotAutomationRun `json:"run"`
	Automation   BotAutomation    `json:"automation"`
	AutoDisabled bool             `json:"auto_disabled"`
	NotifyOwner  bool             `json:"notify_owner"`
}

const botAutomationColumns = `id, owner_user_id, bot_id, device_id, name, cron_expr, timezone, enabled,
	prompt, script_text, script_tools_json, script_sha256, script_approved_sha256,
	script_approved_by_device_id, script_approval_sig, pending_script_text, pending_script_sha256,
	time_limit_seconds, creator_kind, card_version, last_claimed_time, next_run_at, late_after,
	late_notified_at, last_run_at, last_result, consecutive_failures, watch_snapshot_hash,
	watch_snapshot_text, quiet_streak, revision, deleted_at, created_at, updated_at,
	pending_script_tools_json, carried, deleted_by,
	(SELECT r.scheduled_for FROM owner_bot_automation_runs r WHERE r.automation_id = owner_bot_automations.id AND r.state = 'waiting')`

func scanBotAutomation(scanner interface{ Scan(...any) error }) (*BotAutomation, error) {
	var (
		a                                                  BotAutomation
		toolsRaw                                           []byte
		lastClaimed, nextRun, lateAfter, lateNote, lastRun sql.NullTime
		deletedAt                                          sql.NullTime
		pendingTools, carried                              []byte
	)
	if err := scanner.Scan(
		&a.ID, &a.OwnerUserID, &a.BotID, &a.DeviceID, &a.Name, &a.CronExpr, &a.Timezone, &a.Enabled,
		&a.Prompt, &a.ScriptText, &toolsRaw, &a.ScriptSHA256, &a.ScriptApprovedSHA256,
		&a.ScriptApprovedByDeviceID, &a.ScriptApprovalSig, &a.PendingScriptText, &a.PendingScriptSHA256,
		&a.TimeLimitSeconds, &a.CreatorKind, &a.CardVersion, &lastClaimed, &nextRun, &lateAfter,
		&lateNote, &lastRun, &a.LastResult, &a.ConsecutiveFailures, &a.WatchSnapshotHash,
		&a.WatchSnapshotText, &a.QuietStreak, &a.Revision, &deletedAt, &a.CreatedAt, &a.UpdatedAt,
		&pendingTools, &carried, &a.deletedBy, &a.RunRequestedAt,
	); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(carried, &a.carried); err != nil {
		return nil, err
	}
	a.ScriptToolsJSON, a.PendingScriptToolsJSON, a.Carried = json.RawMessage(toolsRaw), json.RawMessage(pendingTools), carriedSummary(a.carried)
	if lastClaimed.Valid {
		t := lastClaimed.Time
		a.LastClaimedTime = &t
	}
	if nextRun.Valid {
		t := nextRun.Time
		a.NextRunAt = &t
	}
	if lateAfter.Valid {
		t := lateAfter.Time
		a.LateAfter = &t
	}
	if lateNote.Valid {
		t := lateNote.Time
		a.LateNotifiedAt = &t
	}
	if lastRun.Valid {
		t := lastRun.Time
		a.LastRunAt = &t
	}
	if deletedAt.Valid {
		t := deletedAt.Time
		a.DeletedAt = &t
	}
	return &a, nil
}

// CanonicalAutomationScriptPayload builds the deterministic JSON payload signed for DomainAutomationScript:
// {"script_sha256":"<lowercase_hex>"}
func CanonicalAutomationScriptPayload(scriptSHA256 string) []byte {
	raw, _ := security.CanonicalJSONValue(map[string]any{
		"script_sha256": strings.ToLower(strings.TrimSpace(scriptSHA256)),
	})
	return raw
}

// ComputeAutomationScriptSHA256 returns SHA-256(script_text + "\n" + canonical_tools_json).
func ComputeAutomationScriptSHA256(scriptText string, toolsJSON json.RawMessage) (string, []byte, error) {
	rawTools, ok := normalizeJSONArray(toolsJSON)
	if !ok {
		return "", nil, ErrOwnerSyncInvalid
	}
	var parsed []any
	if err := json.Unmarshal(rawTools, &parsed); err != nil {
		return "", nil, ErrOwnerSyncInvalid
	}
	canonicalTools, err := json.Marshal(parsed)
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256([]byte(scriptText + "\n" + string(canonicalTools)))
	return hex.EncodeToString(sum[:]), canonicalTools, nil
}

// EvaluateAutomationClaim checks the single-claim invariant for device ownership and schedule monotonicity.
func EvaluateAutomationClaim(autoDeviceID, callerDeviceID string, enabled bool, lastClaimed *time.Time, scheduledFor time.Time) error {
	if !enabled {
		return ErrAutomationDisabled
	}
	if strings.TrimSpace(autoDeviceID) != strings.TrimSpace(callerDeviceID) {
		return ErrAutomationWrongDevice
	}
	if lastClaimed != nil && !scheduledFor.After(*lastClaimed) {
		return ErrAutomationAlreadyClaimed
	}
	return nil
}

// NextAutomationFailureState applies the 5-failure auto-disable rule deterministically.
func NextAutomationFailureState(currentFailures int, runState string) (nextFailures int, autoDisabled bool) {
	if runState == "failed" {
		nextFailures = currentFailures + 1
		return nextFailures, nextFailures >= AutoDisableFailureThreshold
	}
	if runState == "completed" || runState == "quiet" || runState == "woke_bot" {
		return 0, false
	}
	return currentFailures, false
}

// roomForAutomationTx holds the Bot's list of automations until the end of the transaction, so that two at once can't
// both take the last place.
func roomForAutomationTx(ctx context.Context, tx *sql.Tx, userID, botID string) error {
	if err := lockTx(ctx, tx, "automations:"+botID); err != nil {
		return err
	}
	kept, err := countedTx(ctx, tx, `SELECT count(*) FROM owner_bot_automations
		WHERE owner_user_id = $1 AND bot_id = $2 AND deleted_at IS NULL`, userID, botID)
	if err == nil && kept >= MaxActiveAutomationsPerBot {
		return ErrAutomationLimit
	}
	return err
}

func (db *Database) ListBotAutomations(ctx context.Context, userID, botID string, includeDeleted bool) ([]BotAutomation, error) {
	out := []BotAutomation{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+botAutomationColumns+`
			FROM owner_bot_automations
			WHERE owner_user_id = $1 AND ($2 = '' OR bot_id = $2) AND ($3 = true OR deleted_at IS NULL)
			ORDER BY deleted_at IS NOT NULL, created_at DESC, id ASC LIMIT $4`, userID, strings.TrimSpace(botID), includeDeleted, maxAutomationsShown)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			a, err := scanBotAutomation(rows)
			if err != nil {
				return err
			}
			out = append(out, *a)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) CreateBotAutomation(ctx context.Context, userID string, in CreateBotAutomationInput) (*BotAutomation, error) {
	botID := strings.TrimSpace(in.BotID)
	deviceID := strings.TrimSpace(in.DeviceID)
	name := strings.TrimSpace(in.Name)
	cronExpr := strings.TrimSpace(in.CronExpr)
	tz := strings.TrimSpace(in.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	creator := strings.TrimSpace(in.CreatorKind)
	if creator == "" {
		creator = "owner"
	}
	if botID == "" || deviceID == "" || name == "" || len(name) > 200 || len(cronExpr) < 5 || len(cronExpr) > 128 ||
		(in.Prompt == "" && in.ScriptText == "") || len(in.ScriptText) > maxAutomationScriptBytes ||
		(creator != "owner" && creator != "bot") {
		return nil, ErrOwnerSyncInvalid
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return nil, ErrOwnerSyncInvalid
	}
	timeLimit := in.TimeLimitSeconds
	if timeLimit <= 0 {
		timeLimit = 3600
	}
	scriptSHA, canonicalTools, err := ComputeAutomationScriptSHA256(in.ScriptText, in.ScriptToolsJSON)
	if err != nil {
		return nil, err
	}
	if in.ScriptText == "" {
		scriptSHA = ""
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		id = "auto_" + uuid.NewString()
	}
	var out *BotAutomation
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := roomForAutomationTx(ctx, tx, userID, botID); err != nil {
			return err
		}
		cardVer, err := botCanRunTx(ctx, tx, userID, botID, deviceID)
		if err != nil {
			return err
		}
		if err := requireConfirmedDeviceTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		carried, err := carriedByRunTx(ctx, tx, nil)
		if err != nil {
			return err
		}
		approvedSHA, approvedDev, approvalSig := "", "", ""
		pendingText, pendingSHA := "", ""
		var pendingTools any
		if in.ScriptText != "" {
			if creator == "bot" {
				pendingText, pendingSHA, pendingTools = in.ScriptText, scriptSHA, string(canonicalTools)
				enabled = false
			} else if strings.TrimSpace(in.ScriptApprovalSig) != "" {
				dev := strings.TrimSpace(in.ApprovedDeviceID)
				jkt, err := confirmedDeviceUserPresentJKTTx(ctx, tx, userID, dev)
				if err != nil {
					return err
				}
				if _, err := security.VerifySignedRecord(in.ScriptApprovalSig, security.DomainAutomationScript, CanonicalAutomationScriptPayload(scriptSHA), jkt); err != nil {
					return ErrAutomationScriptUnapprove
				}
				approvedSHA, approvedDev, approvalSig = scriptSHA, dev, strings.TrimSpace(in.ScriptApprovalSig)
			}
		}
		a, err := scanBotAutomation(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_automations (
				id, owner_user_id, bot_id, device_id, name, cron_expr, timezone, enabled,
				prompt, script_text, script_tools_json, script_sha256, script_approved_sha256,
				script_approved_by_device_id, script_approval_sig, pending_script_text, pending_script_sha256,
				time_limit_seconds, creator_kind, card_version, next_run_at, late_after, pending_script_tools_json, carried
			) VALUES (
				$1, $2, $3, $4, $5, $6, $7, $8,
				$9, $10, $11::jsonb, $12, $13,
				$14, $15, $16, $17,
				$18, $19, $20, $21, $22, $23::jsonb, $24::jsonb
			) RETURNING `+botAutomationColumns,
			id, userID, botID, deviceID, name, cronExpr, tz, enabled,
			in.Prompt, in.ScriptText, string(canonicalTools), scriptSHA, approvedSHA,
			approvedDev, approvalSig, pendingText, pendingSHA,
			timeLimit, creator, cardVer, in.NextRunAt, in.LateAfter, pendingTools, carriedJSON(carried)))
		if isUniqueViolation(err) {
			return ErrOwnerSyncConflict
		}
		if err != nil {
			return err
		}
		out = a
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAutomation, ID: a.ID})
	})
	return out, err
}
