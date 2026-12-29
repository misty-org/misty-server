package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// A "Run now" waits this long for the Bot's computer.
	requestedRunKept = 7 * 24 * time.Hour
	// A run whose computer never said how it went is given up after this long, or twice its own time limit.
	silentRunKept = 24 * time.Hour
	// How many finished runs of one automation are kept, whatever their age.
	automationRunsKept = 200
)

const automationRunColumns = `id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, job_id, state,
	missed_count, stdout_excerpt, error_text, started_at, finished_at`

func scanAutomationRun(row interface{ Scan(...any) error }) (*BotAutomationRun, error) {
	var run BotAutomationRun
	if err := row.Scan(&run.ID, &run.OwnerUserID, &run.AutomationID, &run.BotID, &run.DeviceID, &run.ScheduledFor,
		&run.JobID, &run.State, &run.MissedCount, &run.StdoutExcerpt, &run.ErrorText, &run.StartedAt, &run.FinishedAt); err != nil {
		return nil, err
	}
	return &run, nil
}

func liveAutomationTx(ctx context.Context, tx *sql.Tx, userID, autoID string) (*BotAutomation, error) {
	found, err := scanBotAutomation(tx.QueryRowContext(ctx, `SELECT `+botAutomationColumns+`
		FROM owner_bot_automations WHERE id = $1 AND owner_user_id = $2 AND deleted_at IS NULL FOR UPDATE`, autoID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOwnerSyncNotFound
	}
	return found, err
}

// mayRunTx holds when an automation may do its work on a computer: the Bot lives there and is turned on, and the owner
// approved the script as it is now.
func (a *BotAutomation) mayRunTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) error {
	if a.ScriptText != "" && (a.ScriptApprovedSHA256 == "" || a.ScriptApprovedSHA256 != a.ScriptSHA256) {
		return ErrAutomationScriptUnapprove
	}
	_, err := botCanRunTx(ctx, tx, userID, a.BotID, deviceID)
	return err
}

// RunBotAutomationNow asks the Bot's computer for one run. It waits until that computer claims it, and asking again
// meanwhile is the same run.
func (db *Database) RunBotAutomationNow(ctx context.Context, userID, autoID string) (*BotAutomationRun, error) {
	autoID = strings.TrimSpace(autoID)
	if autoID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *BotAutomationRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := liveAutomationTx(ctx, tx, userID, autoID)
		if err != nil {
			return err
		}
		if err := cur.mayRunTx(ctx, tx, userID, cur.DeviceID); err != nil {
			return err
		}
		out, err = scanAutomationRun(tx.QueryRowContext(ctx, `SELECT `+automationRunColumns+`
			FROM owner_bot_automation_runs WHERE automation_id = $1 AND state = 'waiting'`, autoID))
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		out, err = scanAutomationRun(tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_automation_runs (id, owner_user_id, automation_id, bot_id, device_id, scheduled_for, state)
			VALUES ($1, $2, $3, $4, $5, $6, 'waiting') RETURNING `+automationRunColumns,
			"arun_"+uuid.NewString(), userID, autoID, cur.BotID, cur.DeviceID, time.Now().UTC()))
		return cmp.Or(err, tellAutomationTx(ctx, tx, userID, autoID))
	})
	return out, err
}

// ClaimRequestedAutomationRun gives the waiting "Run now" of an automation to the Bot's computer, once. An automation
// that is turned off still runs when someone asks for it.
func (db *Database) ClaimRequestedAutomationRun(ctx context.Context, userID, autoID, deviceID string) (*BotAutomationRun, error) {
	autoID, deviceID = strings.TrimSpace(autoID), strings.TrimSpace(deviceID)
	if autoID == "" || deviceID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	var out *BotAutomationRun
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		cur, err := liveAutomationTx(ctx, tx, userID, autoID)
		if err != nil {
			return err
		}
		if cur.DeviceID != deviceID {
			return ErrAutomationWrongDevice
		}
		if err := cur.mayRunTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		out, err = scanAutomationRun(tx.QueryRowContext(ctx, `UPDATE owner_bot_automation_runs SET state = 'running', device_id = $2, started_at = now()
			WHERE automation_id = $1 AND state = 'waiting' RETURNING `+automationRunColumns, autoID, deviceID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAutomationAlreadyClaimed
		}
		if err != nil {
			return err
		}
		out.Carried = &cur.Carried
		// A time that passed while the computer was away is made up for by this run.
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_automations
			SET last_claimed_time = GREATEST(COALESCE(last_claimed_time, now()), now()), late_notified_at = NULL, updated_at = now() WHERE id = $1`, autoID); err != nil {
			return err
		}
		return tellAutomationTx(ctx, tx, userID, autoID)
	})
	return out, err
}

func tellAutomationTx(ctx context.Context, tx *sql.Tx, userID, autoID string) error {
	return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicAutomation, ID: autoID})
}

// skipWaitingAutomationsTx takes back every "Run now" that waits, when the owner stops all Bots.
func skipWaitingAutomationsTx(ctx context.Context, tx *sql.Tx, userID string) error {
	skipped, err := idsTx(ctx, tx, `UPDATE owner_bot_automation_runs SET state = 'skipped', error_text = 'All Bots were stopped.', finished_at = now()
		WHERE state = 'waiting' AND automation_id IN (SELECT id FROM owner_bot_automations WHERE owner_user_id = $1) RETURNING automation_id`, userID)
	if err != nil {
		return err
	}
	for _, id := range skipped {
		if err := tellAutomationTx(ctx, tx, userID, id); err != nil {
			return err
		}
	}
	return nil
}

// CloseOldAutomationRuns gives up on a "Run now" no computer came for, and on runs that never said how they went.
func (db *Database) CloseOldAutomationRuns(ctx context.Context, now time.Time) (int, error) {
	closed := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		type run struct{ userID, autoID string }
		runs := []run{}
		if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var found run
			err := rows.Scan(&found.userID, &found.autoID)
			runs = append(runs, found)
			return err
		}, `UPDATE owner_bot_automation_runs SET finished_at = $1::timestamptz,
				state = CASE state WHEN 'waiting' THEN 'skipped' ELSE 'failed' END,
				error_text = CASE state WHEN 'waiting' THEN 'The Bot''s computer didn''t come for it in time.' ELSE 'The computer never said how it went.' END
			WHERE id IN (SELECT r.id FROM owner_bot_automation_runs r JOIN owner_bot_automations a ON a.id = r.automation_id
				WHERE r.state IN ('waiting', 'running') AND r.started_at < CASE r.state WHEN 'waiting' THEN $1::timestamptz - make_interval(secs => $2)
					ELSE $1::timestamptz - make_interval(secs => GREATEST($3::double precision, a.time_limit_seconds * 2.0)) END
				ORDER BY r.id FOR UPDATE OF r SKIP LOCKED LIMIT 500)
			RETURNING owner_user_id, automation_id`, now.UTC(), requestedRunKept.Seconds(), silentRunKept.Seconds()); err != nil {
			return err
		}
		closed = len(runs)
		for _, found := range runs {
			if err := tellAutomationTx(ctx, tx, found.userID, found.autoID); err != nil {
				return err
			}
		}
		return nil
	})
	return closed, err
}
