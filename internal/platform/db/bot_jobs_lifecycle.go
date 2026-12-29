package db

import (
	"bytes"
	"cmp"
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
		taintSources, ok := moreSources(cur.TaintSources, in.TaintSources)
		if !ok {
			return ErrOwnerSyncInvalid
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
		if state != cur.State {
			return tellJobStateTx(ctx, tx, userID, jobID)
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotJob, ID: jobID})
	})
	return out, err
}

func (j *OwnerBotJob) canEnd() bool {
	return j.State == "queued" || j.State == "running" || j.State == "waiting" || (j.State == "interrupted" && j.StopReason == lostJobReason)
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
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		cur, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `SELECT `+ownerBotJobColumns+`
			FROM owner_bot_jobs WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, jobID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOwnerSyncNotFound
		}
		if err != nil {
			return err
		}
		// A job ends once. Saying so again, or after a stop, changes nothing. One whose computer had gone quiet can still
		// say how it ended.
		if !cur.canEnd() {
			out = cur
			return nil
		}
		finalSec := max(cur.WorkingSeconds, in.WorkingSeconds)
		finalCost := max(cur.CostCents, in.CostCents)
		if len(bytes.TrimSpace(in.RecordedFactsJSON)) == 0 {
			factsBytes = cur.RecordedFactsJSON
		}
		// What the job read decides what memory and the Bot it answers may do with its report, so it only ever grows.
		sourceBytes, ok := moreSources(cur.TaintSources, in.TaintSources)
		if !ok {
			return ErrOwnerSyncInvalid
		}
		updated, err := scanOwnerBotJob(tx.QueryRowContext(ctx, `
			UPDATE owner_bot_jobs
			SET state = $3, report_json = $4::jsonb, recorded_facts_json = $5::jsonb,
				working_seconds = $6, cost_cents = $7, stop_reason = $8,
				taint_private = taint_private OR $9, taint_outside = taint_outside OR $10, taint_sources = $11::jsonb,
				finished_at = now(), updated_at = now()
			WHERE id = $1 AND owner_user_id = $2
			RETURNING `+ownerBotJobColumns,
			jobID, userID, state, string(reportBytes), string(factsBytes),
			finalSec, finalCost, strings.TrimSpace(in.StopReason), in.TaintPrivate, in.TaintOutside, string(sourceBytes)))
		if err != nil {
			return err
		}
		ended := "done"
		if state != "completed" {
			ended = "failed"
		}
		if err := endRunsTx(ctx, tx, []string{jobID}, ended); err != nil {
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
		if err := cmp.Or(rememberJobTx(ctx, tx, userID, updated), answerGroupTx(ctx, tx, userID, updated)); err != nil {
			return err
		}
		return tellJobStateTx(ctx, tx, userID, jobID)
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
		var known bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM owner_bot_jobs WHERE id=$1 AND owner_user_id=$2)`, jobID, userID).Scan(&known); err != nil {
			return err
		}
		if !known {
			return ErrOwnerSyncNotFound
		}
		if err := stopRunFamiliesTx(ctx, tx, userID, []string{jobID}, strings.TrimSpace(reason)); err != nil {
			return err
		}
		var err error
		out, err = scanOwnerBotJob(tx.QueryRowContext(ctx, `SELECT `+ownerBotJobColumns+` FROM owner_bot_jobs WHERE id=$1`, jobID))
		return err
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
