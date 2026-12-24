package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
)

func (db *Database) UpdateBotAutomation(ctx context.Context, userID, autoID string, in UpdateBotAutomationInput) (*BotAutomation, error) {
	autoID = strings.TrimSpace(autoID)
	actor := strings.TrimSpace(in.ActorKind)
	if actor == "" {
		actor = "owner"
	}
	if autoID == "" || (actor != "owner" && actor != "bot") || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *BotAutomation
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanBotAutomation(tx.QueryRowContext(ctx, `SELECT `+botAutomationColumns+`
			FROM owner_bot_automations WHERE id = $1 AND owner_user_id = $2 AND deleted_at IS NULL FOR UPDATE`,
			autoID, userID))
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
		next := *cur
		if in.DeviceID != nil && strings.TrimSpace(*in.DeviceID) != "" {
			next.DeviceID = strings.TrimSpace(*in.DeviceID)
		}
		if in.Name != nil {
			next.Name = strings.TrimSpace(*in.Name)
		}
		if in.CronExpr != nil {
			next.CronExpr = strings.TrimSpace(*in.CronExpr)
		}
		if in.Timezone != nil {
			next.Timezone = strings.TrimSpace(*in.Timezone)
			if _, err := time.LoadLocation(next.Timezone); err != nil {
				return ErrOwnerSyncInvalid
			}
		}
		if in.Enabled != nil {
			next.Enabled = *in.Enabled
			if next.Enabled {
				next.ConsecutiveFailures = 0
			}
		}
		if in.Prompt != nil {
			next.Prompt = *in.Prompt
		}
		if in.TimeLimitSeconds != nil && *in.TimeLimitSeconds > 0 {
			next.TimeLimitSeconds = *in.TimeLimitSeconds
		}
		if in.NextRunAt != nil {
			t := in.NextRunAt.UTC()
			next.NextRunAt = &t
		}
		if in.LateAfter != nil {
			t := in.LateAfter.UTC()
			next.LateAfter = &t
		}
		toolsRaw := next.ScriptToolsJSON
		toolsChanged := len(bytes.TrimSpace(in.ScriptToolsJSON)) > 0
		if toolsChanged {
			toolsRaw = in.ScriptToolsJSON
		}
		if in.ScriptText != nil || (toolsChanged && next.ScriptText != "") {
			scriptText := next.ScriptText
			if in.ScriptText != nil {
				scriptText = *in.ScriptText
			}
			if len(scriptText) > maxAutomationScriptBytes {
				return ErrOwnerSyncInvalid
			}
			newSHA, canonicalTools, err := ComputeAutomationScriptSHA256(scriptText, toolsRaw)
			if err != nil {
				return err
			}
			if actor == "bot" {
				// Keep existing approved script running; stage Bot edit in pending fields until owner signs.
				next.PendingScriptText = scriptText
				next.PendingScriptSHA256 = newSHA
			} else {
				next.ScriptText = scriptText
				next.ScriptToolsJSON = json.RawMessage(canonicalTools)
				next.ScriptSHA256 = newSHA
				next.PendingScriptText = ""
				next.PendingScriptSHA256 = ""
				if strings.TrimSpace(in.ScriptApprovalSig) != "" {
					dev := strings.TrimSpace(in.ApprovedDeviceID)
					jkt, err := confirmedDeviceUserPresentJKTTx(ctx, tx, userID, dev)
					if err != nil {
						return err
					}
					if _, err := security.VerifySignedRecord(in.ScriptApprovalSig, security.DomainAutomationScript, CanonicalAutomationScriptPayload(newSHA), jkt); err != nil {
						return ErrAutomationScriptUnapprove
					}
					next.ScriptApprovedSHA256 = newSHA
					next.ScriptApprovedByDeviceID = dev
					next.ScriptApprovalSig = strings.TrimSpace(in.ScriptApprovalSig)
				} else {
					next.ScriptApprovedSHA256 = ""
					next.ScriptApprovalSig = ""
				}
			}
		}
		if next.Name == "" || len(next.Name) > 200 || len(next.CronExpr) < 5 || (next.Prompt == "" && next.ScriptText == "") {
			return ErrOwnerSyncInvalid
		}
		updated, err := scanBotAutomation(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_automations
			SET device_id = $3, name = $4, cron_expr = $5, timezone = $6, enabled = $7,
				prompt = $8, script_text = $9, script_tools_json = $10::jsonb, script_sha256 = $11,
				script_approved_sha256 = $12, script_approved_by_device_id = $13, script_approval_sig = $14,
				pending_script_text = $15, pending_script_sha256 = $16, time_limit_seconds = $17,
				next_run_at = $18, late_after = $19, consecutive_failures = $20,
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND revision = $21
			RETURNING `+botAutomationColumns,
			autoID, userID, next.DeviceID, next.Name, next.CronExpr, next.Timezone, next.Enabled,
			next.Prompt, next.ScriptText, string(next.ScriptToolsJSON), next.ScriptSHA256,
			next.ScriptApprovedSHA256, next.ScriptApprovedByDeviceID, next.ScriptApprovalSig,
			next.PendingScriptText, next.PendingScriptSHA256, next.TimeLimitSeconds,
			next.NextRunAt, next.LateAfter, next.ConsecutiveFailures, cur.Revision))
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAutomation, ID: autoID})
	})
	return out, err
}
