package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func (db *Database) ApproveAutomationScript(ctx context.Context, userID, autoID, deviceID, sig string) (*BotAutomation, error) {
	autoID, deviceID, sig = strings.TrimSpace(autoID), strings.TrimSpace(deviceID), strings.TrimSpace(sig)
	if autoID == "" || deviceID == "" || sig == "" {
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
		targetText, targetSHA, targetTools := cur.ScriptText, cur.ScriptSHA256, cur.ScriptToolsJSON
		if cur.PendingScriptText != "" {
			targetText, targetSHA = cur.PendingScriptText, cur.PendingScriptSHA256
			if cur.PendingScriptToolsJSON != nil {
				targetTools = cur.PendingScriptToolsJSON
			}
		}
		if targetText == "" || targetSHA == "" {
			return ErrOwnerSyncInvalid
		}
		jkt, err := confirmedDeviceUserPresentJKTTx(ctx, tx, userID, deviceID)
		if err != nil {
			return err
		}
		if _, err := security.VerifySignedRecord(sig, security.DomainAutomationScript, CanonicalAutomationScriptPayload(targetSHA), jkt); err != nil {
			return ErrAutomationScriptUnapprove
		}
		// What was signed is the script with its tools. An edit from before its tools were kept has to be made again.
		if sha, _, err := ComputeAutomationScriptSHA256(targetText, targetTools); err != nil {
			return err
		} else if sha != targetSHA {
			return ErrOwnerSyncConflict
		}
		updated, err := scanBotAutomation(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_automations
			SET script_text = $3, script_sha256 = $4, script_approved_sha256 = $4,
				script_approved_by_device_id = $5, script_approval_sig = $6, script_tools_json = $7::jsonb,
				pending_script_text = '', pending_script_sha256 = '', pending_script_tools_json = NULL,
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+botAutomationColumns, autoID, userID, targetText, targetSHA, deviceID, sig, string(targetTools)))
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAutomation, ID: autoID})
	})
	return out, err
}

func (db *Database) ClaimAutomationRun(ctx context.Context, userID, autoID, deviceID string, scheduledFor time.Time, missedCount int) (*BotAutomationRun, error) {
	autoID, deviceID = strings.TrimSpace(autoID), strings.TrimSpace(deviceID)
	if autoID == "" || deviceID == "" || scheduledFor.IsZero() || missedCount < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *BotAutomationRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := liveAutomationTx(ctx, tx, userID, autoID)
		if err != nil {
			return err
		}
		if err := EvaluateAutomationClaim(cur.DeviceID, deviceID, cur.Enabled, cur.LastClaimedTime, scheduledFor.UTC()); err != nil {
			return err
		}
		if err := cur.mayRunTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_automations
			SET last_claimed_time = $2, late_notified_at = NULL, updated_at = now()
			WHERE id = $1 AND (last_claimed_time IS NULL OR last_claimed_time < $2)`, autoID, scheduledFor.UTC()); err != nil {
			return err
		}
		out, err = scanAutomationRun(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_automation_runs (
				id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, state, missed_count
			) VALUES ($1, $2, $3, $4, $5, $6, 'running', $7) RETURNING `+automationRunColumns,
			"arun_"+uuid.NewString(), userID, autoID, cur.BotID, deviceID, scheduledFor.UTC(), missedCount))
		if err == nil {
			out.Carried = &cur.Carried
		}
		return err
	})
	return out, err
}

func (db *Database) RecordAutomationRunResult(ctx context.Context, userID, runID string, in AutomationRunResultInput) (*AutomationRunOutcome, error) {
	runID = strings.TrimSpace(runID)
	// A computer says stopped when someone stopped the turn.
	if in.State == "stopped" {
		in.State, in.ErrorText = "skipped", cmp.Or(strings.TrimSpace(in.ErrorText), "Stopped.")
	}
	if runID == "" || !validAutoRunStates[in.State] {
		return nil, ErrOwnerSyncInvalid
	}
	stdout := in.StdoutExcerpt
	if len(stdout) > maxAutomationStdoutBytes {
		stdout = stdout[:maxAutomationStdoutBytes]
	}
	if access := runAccessFrom(ctx); access != nil {
		in.JobID = access.run.JobID
	}
	var out *AutomationRunOutcome
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		run, err := scanAutomationRun(tx.QueryRowContext(ctx, `SELECT `+automationRunColumns+`
			FROM owner_bot_automation_runs WHERE id = $1 AND owner_user_id = $2`, runID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if expectedBot := strings.TrimSpace(in.ExpectedBotID); expectedBot != "" && run.BotID != expectedBot {
			return ErrOwnerSyncForbidden
		}
		cur, err := scanBotAutomation(tx.QueryRowContext(ctx, `SELECT `+botAutomationColumns+`
			FROM owner_bot_automations WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, run.AutomationID, userID))
		if err != nil {
			return err
		}
		done, err := scanAutomationRun(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_automation_runs
			SET state = $3, job_id = COALESCE(NULLIF($4,''), job_id), stdout_excerpt = $5, error_text = $6, finished_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND state = 'running'
			RETURNING `+automationRunColumns, runID, userID, in.State, strings.TrimSpace(in.JobID), stdout, strings.TrimSpace(in.ErrorText)))
		if errors.Is(err, sql.ErrNoRows) {
			// A run says how it went once. The first answer stays, and one no computer has claimed has nothing to say.
			if run, err = scanAutomationRun(tx.QueryRowContext(ctx, `SELECT `+automationRunColumns+`
				FROM owner_bot_automation_runs WHERE id = $1`, runID)); err != nil {
				return err
			}
			if run.State == "waiting" {
				return ErrOwnerSyncConflict
			}
			out = &AutomationRunOutcome{Run: *run, Automation: *cur}
			return nil
		}
		if err != nil {
			return err
		}
		run = done
		if _, err := tx.ExecContext(ctx, `DELETE FROM owner_bot_automation_runs WHERE automation_id = $1 AND state NOT IN ('waiting', 'running')
			AND started_at < (SELECT started_at FROM owner_bot_automation_runs WHERE automation_id = $1 ORDER BY started_at DESC OFFSET $2 LIMIT 1)`,
			cur.ID, automationRunsKept); err != nil {
			return err
		}
		nextFail, autoDisabled := NextAutomationFailureState(cur.ConsecutiveFailures, in.State)
		nextEnabled := cur.Enabled
		if autoDisabled {
			nextEnabled = false
		}
		quietStreak := 0
		if in.State == "quiet" {
			quietStreak = cur.QuietStreak + 1
			// Nothing changed, so there is nothing to tell.
			if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_jobs SET seen_at=now() WHERE id=$1 AND owner_user_id=$2 AND bot_id=$3`, run.JobID, userID, run.BotID); err != nil {
				return err
			}
			if err := tellWaitingTx(ctx, tx, userID, run.JobID); err != nil {
				return err
			}
		}
		snapHash, snapText := cur.WatchSnapshotHash, cur.WatchSnapshotText
		if in.WatchSnapshotHash != nil {
			snapHash = *in.WatchSnapshotHash
		}
		if in.WatchSnapshotText != nil {
			snapText = *in.WatchSnapshotText
		}
		updated, err := scanBotAutomation(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_automations
			SET enabled = $3, last_run_at = now(), last_result = $4, consecutive_failures = $5,
				quiet_streak = $6, next_run_at = COALESCE($7, next_run_at), late_after = COALESCE($8, late_after),
				late_notified_at = NULL, watch_snapshot_hash = $9, watch_snapshot_text = $10, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+botAutomationColumns,
			cur.ID, userID, nextEnabled, in.State, nextFail, quietStreak,
			in.NextRunAt, in.LateAfter, snapHash, snapText))
		if err != nil {
			return err
		}
		out = &AutomationRunOutcome{
			Run: *run, Automation: *updated, AutoDisabled: autoDisabled, NotifyOwner: autoDisabled,
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAutomation, ID: cur.ID})
	})
	return out, err
}

func (db *Database) SoftDeleteBotAutomation(ctx context.Context, userID, autoID string) error {
	autoID = strings.TrimSpace(autoID)
	if autoID == "" {
		return ErrOwnerSyncInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE owner_bot_automations
			SET deleted_by = CASE WHEN deleted_at IS NULL OR $3 = '' THEN $3 ELSE deleted_by END,
				deleted_at = COALESCE(deleted_at, now()), enabled = false, revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2`, autoID, userID, agentKey(ctx))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrOwnerSyncNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_automation_runs SET state = 'skipped', error_text = 'The automation was deleted.', finished_at = now()
			WHERE automation_id = $1 AND state = 'waiting'`, autoID); err != nil {
			return err
		}
		return tellAutomationTx(ctx, tx, userID, autoID)
	})
}

func (db *Database) PurgeDeletedBotAutomations(ctx context.Context, olderThan time.Time) (int, error) {
	if olderThan.IsZero() {
		olderThan = time.Now().UTC().Add(-AutomationSoftDeleteRetention)
	}
	var count int64
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM owner_bot_automations
			WHERE deleted_at IS NOT NULL AND deleted_at < $1`, olderThan.UTC())
		if err != nil {
			return err
		}
		count, err = res.RowsAffected()
		return err
	})
	return int(count), err
}

func (db *Database) ListAutomationRuns(ctx context.Context, userID, autoID string, limit int) ([]BotAutomationRun, error) {
	autoID = strings.TrimSpace(autoID)
	if autoID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	out := []BotAutomationRun{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			run, err := scanAutomationRun(rows)
			if err == nil {
				out = append(out, *run)
			}
			return err
		}, `SELECT `+automationRunColumns+` FROM owner_bot_automation_runs
			WHERE owner_user_id = $1 AND automation_id = $2 ORDER BY started_at DESC, id DESC LIMIT $3`, userID, autoID, limit)
	})
	return out, err
}

func (db *Database) GetBotAutomation(ctx context.Context, userID, autoID string) (*BotAutomation, error) {
	autoID = strings.TrimSpace(autoID)
	if autoID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *BotAutomation
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		a, err := scanBotAutomation(tx.QueryRowContext(ctx, `SELECT `+botAutomationColumns+`
			FROM owner_bot_automations WHERE id = $1 AND owner_user_id = $2`, autoID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		out = a
		return nil
	})
	return out, err
}

// RestoreBotAutomation takes an automation back out of the trash. An agent can only take back what it deleted itself.
func (db *Database) RestoreBotAutomation(ctx context.Context, userID, autoID string) (*BotAutomation, error) {
	autoID = strings.TrimSpace(autoID)
	if autoID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *BotAutomation
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		found, err := scanBotAutomation(tx.QueryRowContext(ctx, `SELECT `+botAutomationColumns+`
			FROM owner_bot_automations WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, autoID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if out = found; found.DeletedAt == nil {
			return nil
		}
		if by := agentKey(ctx); by != "" && by != found.deletedBy {
			return ErrNotYoursToRestore
		}
		if err := roomForAutomationTx(ctx, tx, userID, found.BotID); err != nil {
			return err
		}
		out, err = scanBotAutomation(tx.QueryRowContext(ctx, `UPDATE owner_bot_automations
			SET deleted_at = NULL, deleted_by = '', revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+botAutomationColumns, autoID, userID))
		return cmp.Or(err, tellAutomationTx(ctx, tx, userID, autoID))
	})
	return out, err
}
