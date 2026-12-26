package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

func (db *Database) UpdateBotJobProgress(ctx context.Context, userID, jobID string, in UpdateBotJobProgressInput) (*OwnerBotJob, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	if in.State != "" && in.State != "queued" && in.State != "running" && in.State != "waiting" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotJob
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `SELECT `+ownerBotJobColumns+`
			FROM owner_bot_jobs WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, jobID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if cur.State != "queued" && cur.State != "running" && cur.State != "waiting" {
			return ErrBotJobNotActive
		}
		state := cur.State
		if in.State != "" {
			state = in.State
		}
		title := cur.Title
		if in.Title != nil {
			title = strings.TrimSpace(*in.Title)
		}
		plan := []byte(cur.PlanJSON)
		if len(bytes.TrimSpace(in.PlanJSON)) > 0 {
			var ok bool
			if plan, ok = normalizeJSONArray(in.PlanJSON); !ok {
				return ErrOwnerSyncInvalid
			}
		}
		done := []byte(cur.DoneWhenJSON)
		if len(bytes.TrimSpace(in.DoneWhenJSON)) > 0 {
			var ok bool
			if done, ok = normalizeJSONArray(in.DoneWhenJSON); !ok {
				return ErrOwnerSyncInvalid
			}
		}
		facts := []byte(cur.RecordedFactsJSON)
		if len(bytes.TrimSpace(in.RecordedFactsJSON)) > 0 {
			var ok bool
			if facts, ok = normalizeJSONArray(in.RecordedFactsJSON); !ok {
				return ErrOwnerSyncInvalid
			}
		}
		taintSources := []byte(cur.TaintSources)
		if len(bytes.TrimSpace(in.TaintSources)) > 0 {
			var ok bool
			if taintSources, ok = normalizeJSONArray(in.TaintSources); !ok {
				return ErrOwnerSyncInvalid
			}
		}
		stuckTurns := cur.StuckTurns
		if in.StuckTurns != nil && *in.StuckTurns >= 0 {
			stuckTurns = *in.StuckTurns
		}
		workSec := cur.WorkingSeconds
		if in.WorkingSeconds != nil && *in.WorkingSeconds >= 0 {
			workSec = *in.WorkingSeconds
		}
		costCents := cur.CostCents
		if in.CostCents != nil && *in.CostCents >= 0 {
			costCents = *in.CostCents
		}
		tPriv := cur.TaintPrivate
		if in.TaintPrivate != nil {
			tPriv = tPriv || *in.TaintPrivate
		}
		tOut := cur.TaintOutside
		if in.TaintOutside != nil {
			tOut = tOut || *in.TaintOutside
		}
		updated, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_jobs
			SET state = $3, title = $4, plan_json = $5::jsonb, done_when_json = $6::jsonb,
				recorded_facts_json = $7::jsonb, stuck_turns = $8, working_seconds = $9, cost_cents = $10,
				taint_private = $11, taint_outside = $12, taint_sources = $13::jsonb,
				started_at = COALESCE(started_at, CASE WHEN $3 = 'running' THEN now() ELSE NULL END),
				last_heartbeat_at = now(), updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+ownerBotJobColumns,
			jobID, userID, state, title, string(plan), string(done), string(facts),
			stuckTurns, workSec, costCents, tPriv, tOut, string(taintSources)))
		if err != nil {
			return err
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotJob, ID: jobID})
	})
	return out, err
}

func (db *Database) CompleteBotJobWithReport(ctx context.Context, userID, jobID string, in CompleteBotJobInput) (*OwnerBotJob, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = "completed"
	}
	if state != "completed" && state != "failed" && state != "stuck" {
		return nil, ErrOwnerSyncInvalid
	}
	reportBytes, okR := normalizeJSONObject(in.ReportJSON)
	factsBytes, okF := normalizeJSONArray(in.RecordedFactsJSON)
	if !okR || !okF || in.WorkingSeconds < 0 || in.CostCents < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotJob
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `SELECT `+ownerBotJobColumns+`
			FROM owner_bot_jobs WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, jobID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		finalSec := max(cur.WorkingSeconds, in.WorkingSeconds)
		finalCost := max(cur.CostCents, in.CostCents)
		if len(bytes.TrimSpace(in.RecordedFactsJSON)) == 0 {
			factsBytes = cur.RecordedFactsJSON
		}
		updated, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_jobs
			SET state = $3, report_json = $4::jsonb, recorded_facts_json = $5::jsonb,
				working_seconds = $6, cost_cents = $7, stop_reason = $8,
				finished_at = now(), updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+ownerBotJobColumns,
			jobID, userID, state, string(reportBytes), string(factsBytes),
			finalSec, finalCost, strings.TrimSpace(in.StopReason)))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_run_passes SET revoked_at = now()
			WHERE owner_user_id = $1 AND job_id = $2 AND revoked_at IS NULL`, userID, jobID); err != nil {
			return err
		}
		if finalSec > 0 || finalCost > 0 {
			if _, err := addDailyUsageTx(ctx, tx, userID, cur.BotID, utcDayKey(time.Now()), finalSec, finalCost); err != nil {
				return err
			}
		}
		if cur.QueueEntryID != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM owner_queued_messages
				WHERE owner_user_id = $1 AND id = $2 AND state = 'taken'`, userID, cur.QueueEntryID); err != nil {
				return err
			}
		}
		out = updated
		if err := rememberJobTx(ctx, tx, userID, updated); err != nil {
			return err
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotJob, ID: jobID})
	})
	return out, err
}

func (db *Database) StopBotJob(ctx context.Context, userID, jobID, reason string) (*OwnerBotJob, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	if strings.TrimSpace(reason) == "" {
		reason = "stopped_by_owner"
	}
	var out *OwnerBotJob
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `SELECT `+ownerBotJobColumns+`
			FROM owner_bot_jobs WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, jobID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		updated, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_jobs
			SET state = 'stopped', stop_reason = $3, finished_at = COALESCE(finished_at, now()), updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+ownerBotJobColumns, jobID, userID, strings.TrimSpace(reason)))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_run_passes SET revoked_at = now()
			WHERE owner_user_id = $1 AND job_id = $2 AND revoked_at IS NULL`, userID, jobID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_questions SET state = 'canceled', answered_at = now()
			WHERE owner_user_id = $1 AND job_id = $2 AND state = 'pending'`, userID, jobID); err != nil {
			return err
		}
		if cur.QueueEntryID != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM owner_queued_messages
				WHERE owner_user_id = $1 AND id = $2 AND state = 'taken'`, userID, cur.QueueEntryID); err != nil {
				return err
			}
		}
		out = updated
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotJob, ID: jobID})
	})
	return out, err
}

func (db *Database) HeartbeatBotJob(ctx context.Context, userID, jobID, deviceID string) error {
	jobID = strings.TrimSpace(jobID)
	deviceID = strings.TrimSpace(deviceID)
	if jobID == "" || deviceID == "" {
		return ErrOwnerSyncInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		var queueEntryID string
		err := tx.QueryRowContext(ctx, `
			UPDATE owner_bot_jobs
			SET last_heartbeat_at = now(), updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND device_id = $3 AND state IN ('queued','running','waiting')
			RETURNING queue_entry_id
		`, jobID, userID, deviceID).Scan(&queueEntryID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		if queueEntryID != "" {
			_, err = tx.ExecContext(ctx, `UPDATE owner_queued_messages SET last_sign_of_life = now()
				WHERE owner_user_id = $1 AND id = $2 AND state = 'taken'`, userID, queueEntryID)
		}
		return err
	})
}
