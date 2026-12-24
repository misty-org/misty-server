package db

import (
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
		targetText, targetSHA := cur.ScriptText, cur.ScriptSHA256
		if cur.PendingScriptText != "" {
			targetText, targetSHA = cur.PendingScriptText, cur.PendingScriptSHA256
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
		updated, err := scanBotAutomation(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_automations
			SET script_text = $3, script_sha256 = $4, script_approved_sha256 = $4,
				script_approved_by_device_id = $5, script_approval_sig = $6,
				pending_script_text = '', pending_script_sha256 = '',
				revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+botAutomationColumns, autoID, userID, targetText, targetSHA, deviceID, sig))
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
		cur, err := scanBotAutomation(tx.QueryRowContext(ctx, `SELECT `+botAutomationColumns+`
			FROM owner_bot_automations WHERE id = $1 AND owner_user_id = $2 AND deleted_at IS NULL FOR UPDATE`,
			autoID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if err := EvaluateAutomationClaim(cur.DeviceID, deviceID, cur.Enabled, cur.LastClaimedTime, scheduledFor.UTC()); err != nil {
			return err
		}
		if cur.ScriptText != "" && (cur.ScriptApprovedSHA256 == "" || cur.ScriptApprovedSHA256 != cur.ScriptSHA256) {
			return ErrAutomationScriptUnapprove
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_automations
			SET last_claimed_time = $2, late_notified_at = NULL, updated_at = now()
			WHERE id = $1 AND (last_claimed_time IS NULL OR last_claimed_time < $2)`, autoID, scheduledFor.UTC()); err != nil {
			return err
		}
		runID := "arun_" + uuid.NewString()
		var run BotAutomationRun
		var finished sql.NullTime
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_automation_runs (
				id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, state, missed_count
			) VALUES ($1, $2, $3, $4, $5, $6, 'running', $7)
			RETURNING id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, job_id, state,
				missed_count, stdout_excerpt, error_text, started_at, finished_at
		`, runID, userID, autoID, cur.BotID, deviceID, scheduledFor.UTC(), missedCount).Scan(
			&run.ID, &run.OwnerUserID, &run.AutomationID, &run.BotID, &run.DeviceID, &run.ScheduledFor,
			&run.JobID, &run.State, &run.MissedCount, &run.StdoutExcerpt, &run.ErrorText, &run.StartedAt, &finished); err != nil {
			return err
		}
		if finished.Valid {
			t := finished.Time
			run.FinishedAt = &t
		}
		out = &run
		return nil
	})
	return out, err
}

func (db *Database) RecordAutomationRunResult(ctx context.Context, userID, runID string, in AutomationRunResultInput) (*AutomationRunOutcome, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" || !validAutoRunStates[in.State] || in.State == "running" {
		return nil, ErrOwnerSyncInvalid
	}
	stdout := in.StdoutExcerpt
	if len(stdout) > maxAutomationStdoutBytes {
		stdout = stdout[:maxAutomationStdoutBytes]
	}
	var out *AutomationRunOutcome
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if expectedBot := strings.TrimSpace(in.ExpectedBotID); expectedBot != "" {
			var runBotID string
			err := tx.QueryRowContext(ctx, `SELECT bot_id FROM owner_bot_automation_runs
				WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, runID, userID).Scan(&runBotID)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			if err != nil {
				return err
			}
			if runBotID != expectedBot {
				return ErrOwnerSyncForbidden
			}
		}
		var run BotAutomationRun
		var finished sql.NullTime
		err := tx.QueryRowContext(ctx, `
			UPDATE owner_bot_automation_runs
			SET state = $3, job_id = COALESCE(NULLIF($4,''), job_id), stdout_excerpt = $5, error_text = $6, finished_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, job_id, state,
				missed_count, stdout_excerpt, error_text, started_at, finished_at
		`, runID, userID, in.State, strings.TrimSpace(in.JobID), stdout, strings.TrimSpace(in.ErrorText)).Scan(
			&run.ID, &run.OwnerUserID, &run.AutomationID, &run.BotID, &run.DeviceID, &run.ScheduledFor,
			&run.JobID, &run.State, &run.MissedCount, &run.StdoutExcerpt, &run.ErrorText, &run.StartedAt, &finished)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if finished.Valid {
			t := finished.Time
			run.FinishedAt = &t
		}
		cur, err := scanBotAutomation(tx.QueryRowContext(ctx, `SELECT `+botAutomationColumns+`
			FROM owner_bot_automations WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, run.AutomationID, userID))
		if err != nil {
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
			Run: run, Automation: *updated, AutoDisabled: autoDisabled, NotifyOwner: autoDisabled,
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
			SET deleted_at = COALESCE(deleted_at, now()), enabled = false, revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2`, autoID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrOwnerSyncNotFound
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAutomation, ID: autoID})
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
		rows, err := tx.QueryContext(ctx, `
			SELECT id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, job_id, state,
				missed_count, stdout_excerpt, error_text, started_at, finished_at
			FROM owner_bot_automation_runs
			WHERE owner_user_id = $1 AND automation_id = $2
			ORDER BY started_at DESC, id DESC LIMIT $3`, userID, autoID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r BotAutomationRun
			var finished sql.NullTime
			if err := rows.Scan(&r.ID, &r.OwnerUserID, &r.AutomationID, &r.BotID, &r.DeviceID, &r.ScheduledFor,
				&r.JobID, &r.State, &r.MissedCount, &r.StdoutExcerpt, &r.ErrorText, &r.StartedAt, &finished); err != nil {
				return err
			}
			if finished.Valid {
				t := finished.Time
				r.FinishedAt = &t
			}
			out = append(out, r)
		}
		return rows.Err()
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

func (db *Database) RestoreBotAutomation(ctx context.Context, userID, autoID string) (*BotAutomation, error) {
	autoID = strings.TrimSpace(autoID)
	if autoID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *BotAutomation
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		a, err := scanBotAutomation(tx.QueryRowContext(ctx, `UPDATE owner_bot_automations
			SET deleted_at = NULL, revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+botAutomationColumns, autoID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		out = a
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAutomation, ID: autoID})
	})
	return out, err
}

func (db *Database) RunBotAutomationNow(ctx context.Context, userID, autoID string) (*BotAutomationRun, error) {
	autoID = strings.TrimSpace(autoID)
	if autoID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *BotAutomationRun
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
		if cur.ScriptText != "" && (cur.ScriptApprovedSHA256 == "" || cur.ScriptApprovedSHA256 != cur.ScriptSHA256) {
			return ErrAutomationScriptUnapprove
		}
		now := time.Now().UTC()
		runID := "arun_" + uuid.NewString()
		var run BotAutomationRun
		var finished sql.NullTime
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_automation_runs (
				id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, state, missed_count
			) VALUES ($1, $2, $3, $4, $5, $6, 'running', 0)
			RETURNING id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, job_id, state,
				missed_count, stdout_excerpt, error_text, started_at, finished_at
		`, runID, userID, autoID, cur.BotID, cur.DeviceID, now).Scan(
			&run.ID, &run.OwnerUserID, &run.AutomationID, &run.BotID, &run.DeviceID, &run.ScheduledFor,
			&run.JobID, &run.State, &run.MissedCount, &run.StdoutExcerpt, &run.ErrorText, &run.StartedAt, &finished); err != nil {
			return err
		}
		if finished.Valid {
			t := finished.Time
			run.FinishedAt = &t
		}
		out = &run
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAutomation, ID: autoID})
	})
	return out, err
}
