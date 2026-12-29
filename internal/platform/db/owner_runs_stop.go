package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

// StopRun stops a run, whatever started it and whatever it started, on every computer.
func (db *Database) StopRun(ctx context.Context, userID, runID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := ownerRunTx(ctx, tx, userID, runID); err != nil {
			return err
		}
		return stopRunFamiliesTx(ctx, tx, userID, []string{runID}, "stopped_by_owner")
	})
}

// StopRunBranch stops a run and what it started. The runs above and beside it go on.
func (db *Database) StopRunBranch(ctx context.Context, userID, runID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		run, err := ownerRunTx(ctx, tx, userID, runID)
		if err != nil {
			return err
		}
		branch, err := runBranchTx(ctx, tx, run)
		if err != nil {
			return err
		}
		return stopRunsTx(ctx, tx, userID, branch, "stopped_by_owner")
	})
}

// runBranchTx is a run with the whole job it goes on with, and everything that job started.
func runBranchTx(ctx context.Context, tx *sql.Tx, run *OwnerRun) ([]string, error) {
	started, jobs := map[string][]string{}, map[string][]string{}
	first := map[string]string{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var id, parentID, firstID string
		if err := rows.Scan(&id, &parentID, &firstID); err != nil {
			return err
		}
		first[id] = firstID
		jobs[firstID] = append(jobs[firstID], id)
		started[parentID] = append(started[parentID], id)
		return nil
	}, `SELECT id,parent_run_id,`+firstRunSQL+` FROM owner_runs WHERE root_run_id=$1`, run.RootRunID); err != nil {
		return nil, err
	}
	branch, seen := []string{run.ID}, map[string]bool{run.ID: true}
	for at := 0; at < len(branch); at++ {
		for _, ids := range [][]string{jobs[first[branch[at]]], started[branch[at]]} {
			for _, id := range ids {
				if !seen[id] {
					seen[id] = true
					branch = append(branch, id)
				}
			}
		}
	}
	return branch, nil
}

// stopRunFamiliesTx stops some runs with everything around them. A job that never registered a run is stopped by its id.
func stopRunFamiliesTx(ctx context.Context, tx *sql.Tx, userID string, runIDs []string, reason string) error {
	if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
		return err
	}
	family, err := idsTx(ctx, tx, `SELECT id FROM owner_runs WHERE owner_user_id=$1 AND root_run_id IN (
		SELECT root_run_id FROM owner_runs WHERE owner_user_id=$1 AND id=ANY($2)) UNION SELECT unnest($2::text[])`, userID, pq.Array(runIDs))
	if err != nil {
		return err
	}
	return stopRunsTx(ctx, tx, userID, family, reason)
}

// stopBotRunsTx stops every Bot's work and what the Bots started. An agent that asked one goes on.
func stopBotRunsTx(ctx context.Context, tx *sql.Tx, userID, reason string) error {
	if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
		return err
	}
	runIDs, err := idsTx(ctx, tx, `WITH RECURSIVE bots(id) AS (
			SELECT id FROM owner_runs WHERE owner_user_id=$1 AND kind='bot' AND stopped_at IS NULL
			UNION SELECT r.id FROM owner_runs r JOIN bots b ON r.parent_run_id=b.id WHERE r.owner_user_id=$1)
		SELECT id FROM bots UNION SELECT id FROM owner_bot_jobs WHERE owner_user_id=$1 AND state IN ('queued','running','waiting')`, userID)
	if err != nil {
		return err
	}
	if err := stopRunsTx(ctx, tx, userID, runIDs, reason); err != nil {
		return err
	}
	if err := closeExchangesTx(ctx, tx, userID, "canceled", `owner_user_id=$2`, userID); err != nil {
		return err
	}
	return skipWaitingAutomationsTx(ctx, tx, userID)
}

// stopRunsTx stops runs: their passes, their open questions, their Bots' jobs and what those asked other Bots for. A job
// they led to is stopped as well when its computer hasn't registered a run for it yet.
func stopRunsTx(ctx context.Context, tx *sql.Tx, userID string, runIDs []string, reason string) error {
	runIDs, err := idsTx(ctx, tx, `WITH RECURSIVE work(id) AS (SELECT unnest($2::text[])
		UNION SELECT j.id FROM owner_bot_jobs j JOIN work w ON j.parent_job_id=w.id WHERE j.parent_job_id<>'' AND j.owner_user_id=$1) SELECT id FROM work`,
		userID, pq.Array(runIDs))
	if err != nil {
		return err
	}
	stopped, err := idsTx(ctx, tx, `UPDATE owner_runs SET stopped_at=now(),finished_at=COALESCE(finished_at,now()),lost_at=NULL,
			state=CASE WHEN state='running' THEN 'stopped' ELSE state END
		WHERE owner_user_id=$1 AND id=ANY($2) AND stopped_at IS NULL RETURNING id`, userID, pq.Array(runIDs))
	if err != nil {
		return err
	}
	if err := revokeRunPassesTx(ctx, tx, runIDs); err != nil {
		return err
	}
	canceled, err := idsTx(ctx, tx, `UPDATE owner_bot_questions SET state='canceled',answered_at=now()
		WHERE owner_user_id=$1 AND run_id=ANY($2) AND state='pending' RETURNING id`, userID, pq.Array(runIDs))
	if err != nil {
		return err
	}
	for _, id := range canceled {
		if err := tellQuestionTx(ctx, tx, userID, id); err != nil {
			return err
		}
	}
	if err := stopJobsTx(ctx, tx, userID, runIDs, reason); err != nil {
		return err
	}
	if err := closeExchangesTx(ctx, tx, userID, "canceled", `owner_user_id=$2 AND (from_job_id=ANY($3) OR to_job_id=ANY($3))`,
		userID, pq.Array(runIDs)); err != nil {
		return err
	}
	for _, id := range stopped {
		if err := tellRunTx(ctx, tx, userID, id); err != nil {
			return err
		}
	}
	return nil
}

// stopJobsTx stops the Bot jobs behind some runs and frees the messages they were working on. One that only seemed to be
// over because its computer went quiet is stopped too, so it can't come back.
func stopJobsTx(ctx context.Context, tx *sql.Tx, userID string, jobIDs []string, reason string) error {
	stopped, err := idsTx(ctx, tx, `WITH stopped AS (
			UPDATE owner_bot_jobs SET state='stopped',stop_reason=$3,finished_at=now(),updated_at=now()
			WHERE owner_user_id=$1 AND id=ANY($2) AND (state IN ('queued','running','waiting') OR `+lostJobSQL+`) RETURNING id,queue_entry_id),
		freed AS (DELETE FROM owner_queued_messages q USING stopped s WHERE q.owner_user_id=$1 AND q.id=s.queue_entry_id AND q.state='taken')
		SELECT id FROM stopped`, userID, pq.Array(jobIDs), reason)
	if err != nil {
		return err
	}
	for _, id := range stopped {
		if err := tellJobStateTx(ctx, tx, userID, id); err != nil {
			return err
		}
	}
	return nil
}

// endRunsTx ends runs whose own work is over. What they started goes on. One that was lost, and whose computer says now
// how it ended, takes that and can't come back anymore.
func endRunsTx(ctx context.Context, tx *sql.Tx, runIDs []string, state string) error {
	return closeRunsTx(ctx, tx, runIDs, state, false)
}

// loseRunsTx ends runs whose computer went quiet. The same computer can take them up again.
func loseRunsTx(ctx context.Context, tx *sql.Tx, runIDs []string) error {
	return closeRunsTx(ctx, tx, runIDs, "failed", true)
}

func closeRunsTx(ctx context.Context, tx *sql.Tx, runIDs []string, state string, lost bool) error {
	type ended struct{ id, owner string }
	runs := []ended{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var run ended
		err := rows.Scan(&run.id, &run.owner)
		runs = append(runs, run)
		return err
	}, `UPDATE owner_runs SET state=$2,finished_at=now(),lost_at=CASE WHEN $3 THEN now() END
		WHERE id=ANY($1) AND stopped_at IS NULL AND (state='running' OR (lost_at IS NOT NULL AND NOT $3)) RETURNING id,owner_user_id`,
		pq.Array(runIDs), state, lost); err != nil {
		return err
	}
	if err := revokeRunPassesTx(ctx, tx, runIDs); err != nil {
		return err
	}
	for _, run := range runs {
		if err := tellRunTx(ctx, tx, run.owner, run.id); err != nil {
			return err
		}
	}
	return nil
}

func tellRunTx(ctx context.Context, tx *sql.Tx, userID, runID string) error {
	return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicRuns, ID: runID})
}

const (
	lostJobReason = "device_vanished"
	// A Bot's job that only ended because its computer went quiet.
	lostJobSQL = `(state='interrupted' AND stop_reason='` + lostJobReason + `')`
)

// keepRunGoingTx checks that a run may go on, and takes it up again when it only ended because its computer went quiet.
// One that was stopped, or that its computer ended, stays that way.
func keepRunGoingTx(ctx context.Context, tx *sql.Tx, run *OwnerRun) (*OwnerRun, error) {
	if run.Stopped {
		return nil, ErrRunStopped
	}
	if run.State != "running" && !run.lost {
		return nil, ErrBotJobNotActive
	}
	if err := requireRunRoomTx(ctx, tx, run.RootRunID); err != nil {
		return nil, err
	}
	if run.BotID != "" {
		if _, err := botCanRunTx(ctx, tx, run.OwnerUserID, run.BotID, run.DeviceID); err != nil {
			return nil, err
		}
	}
	if run.State == "running" {
		return run, nil
	}
	if run.JobID != "" {
		if err := keepJobGoingTx(ctx, tx, run.OwnerUserID, run.JobID); err != nil {
			return nil, err
		}
	}
	back, err := scanOwnerRun(tx.QueryRowContext(ctx, `UPDATE owner_runs SET state='running',finished_at=NULL,lost_at=NULL
		WHERE id=$1 RETURNING `+ownerRunColumns, run.ID))
	if err != nil {
		return nil, err
	}
	return back, tellRunTx(ctx, tx, run.OwnerUserID, run.ID)
}

// keepJobGoingTx takes up the Bot job behind a lost run, unless its conversation went on with another one.
func keepJobGoingTx(ctx context.Context, tx *sql.Tx, userID, jobID string) error {
	var active, lost, busy bool
	err := tx.QueryRowContext(ctx, `SELECT state IN ('queued','running','waiting'),`+lostJobSQL+`,EXISTS(SELECT 1 FROM owner_bot_jobs o
			WHERE o.owner_user_id=j.owner_user_id AND o.session_id=j.session_id AND o.id<>j.id AND o.state IN ('queued','running','waiting'))
		FROM owner_bot_jobs j WHERE id=$1 AND owner_user_id=$2 FOR UPDATE`, jobID, userID).Scan(&active, &lost, &busy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrOwnerSyncNotFound
	case err != nil:
		return err
	case active:
		return nil
	case !lost:
		return ErrBotJobNotActive
	case busy:
		return ErrBotBusy
	}
	if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_jobs SET state='running',stop_reason='',finished_at=NULL,seen_at=NULL,last_heartbeat_at=now(),updated_at=now()
		WHERE id=$1`, jobID); err != nil {
		return err
	}
	return tellJobStateTx(ctx, tx, userID, jobID)
}

// TidyRuns ends runs whose computer is gone and lets old ones go.
func (db *Database) TidyRuns(ctx context.Context, now time.Time) (int, error) {
	const gone = `r.state='running' AND r.started_at<$1 AND NOT EXISTS (
		SELECT 1 FROM owner_run_passes p WHERE p.run_id=r.id AND p.expires_at>$1)`
	owners := []string{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		owners, err = idsTx(ctx, tx, `SELECT DISTINCT r.owner_user_id FROM owner_runs r WHERE `+gone, now.Add(-lostRunAfter))
		return err
	})
	ended, failures := 0, []error{err}
	for _, userID := range owners {
		// The same lock as a stop and a renewed pass, one owner at a time.
		failures = append(failures, db.serviceTx(ctx, func(tx *sql.Tx) error {
			if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
				return err
			}
			lost, err := idsTx(ctx, tx, `SELECT r.id FROM owner_runs r WHERE r.owner_user_id=$2 AND `+gone, now.Add(-lostRunAfter), userID)
			ended += len(lost)
			return cmp.Or(err, loseRunsTx(ctx, tx, lost))
		}))
	}
	failures = append(failures, db.serviceTx(ctx, func(tx *sql.Tx) error {
		for old, before := range map[string]time.Time{
			`owner_run_changes WHERE created_at<$1`:  now.Add(-2 * time.Hour),
			`owner_run_passes WHERE expires_at<$1`:   now.Add(-24 * time.Hour),
			`owner_run_requests WHERE created_at<$1`: now.Add(-runRequestsKept),
		} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+old, before); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM owner_runs WHERE root_run_id IN (SELECT r.id FROM owner_runs r
			WHERE r.id=r.root_run_id AND r.finished_at<$1 AND NOT EXISTS (
				SELECT 1 FROM owner_runs m WHERE m.root_run_id=r.id AND (m.finished_at IS NULL OR m.finished_at>=$1))
			ORDER BY r.finished_at LIMIT $2)`, now.Add(-runsKept), oldFamiliesAtOnce)
		return err
	}))
	return ended, errors.Join(failures...)
}
