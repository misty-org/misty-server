package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
)

// CancelQueuedMessage takes back a waiting message while briefly preserving its attachments for re-submission.
func (db *Database) CancelQueuedMessage(ctx context.Context, userID, id string) error {
	_, err := db.WithdrawQueuedMessage(ctx, userID, id)
	return err
}

// WithdrawQueuedMessage takes back a waiting entry, releasing its attachments for "Choose another device".
func (db *Database) WithdrawQueuedMessage(ctx context.Context, userID, id string) ([]string, error) {
	preserved := []string{}
	err := db.changeQueued(ctx, userID, id, func(tx *sql.Tx, message QueuedMessage) error {
		// What a computer took is being done, so it can only be stopped.
		if message.State == "taken" {
			return ErrQueueTaken
		}
		rows, err := tx.QueryContext(ctx, `UPDATE owner_queued_attachments SET message_id=NULL,created_at=now()
			WHERE owner_user_id=$1 AND message_id=$2 RETURNING id`, userID, id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var attID string
			if err := rows.Scan(&attID); err != nil {
				rows.Close()
				return err
			}
			preserved = append(preserved, attID)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM owner_queued_messages WHERE owner_user_id=$1 AND id=$2`, userID, id)
		return err
	})
	return preserved, err
}

// TakeQueuedMessage atomically claims a waiting entry for deviceID. The unique partial index guarantees
// at most one 'taken' entry in each of a Bot's conversations, while entries for other offline devices step aside.
func (db *Database) TakeQueuedMessage(ctx context.Context, userID, deviceID, id string) error {
	return db.changeQueued(ctx, userID, id, func(tx *sql.Tx, message QueuedMessage) error {
		if message.TargetDeviceID != deviceID || message.State == "refused" {
			return ErrOwnerSyncForbidden
		}
		if message.State == "taken" {
			// The computer tries a Bot's message again after a start that didn't work out, or after a restart. The job is
			// named after the message, so it is never made twice. An ordinary chat's message belongs to whichever window
			// took it.
			if !strings.HasPrefix(message.Op, "bot.") {
				return ErrQueueTaken
			}
			_, err := tx.ExecContext(ctx, `UPDATE owner_queued_messages SET last_sign_of_life=now()
				WHERE owner_user_id=$1 AND id=$2 AND state='taken'`, userID, id)
			return err
		}
		// A message from before the queue kept exchanges has none.
		if message.Op == OpBotDelegate && message.exchangeID != "" {
			if err := requireQueuedExchangeTx(ctx, tx, userID, message.exchangeID); errors.Is(err, ErrOwnerSyncNotFound) {
				return ErrExchangeNotOpen
			} else if err != nil {
				return err
			}
		}
		if message.BotID != "" {
			// A job that came back after its computer was quiet no longer has its message to hold the conversation.
			var back bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM owner_bot_jobs j WHERE j.owner_user_id=$1 AND j.session_id=$2
				AND j.state IN ('queued','running','waiting') AND j.queue_entry_id<>'' AND NOT EXISTS (
					SELECT 1 FROM owner_queued_messages q WHERE q.owner_user_id=$1 AND q.id=j.queue_entry_id))`, userID, message.SessionID).Scan(&back); err != nil {
				return err
			}
			if back {
				return ErrBotBusy
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE owner_queued_messages SET state='taken',last_sign_of_life=now()
			WHERE owner_user_id=$1 AND id=$2 AND state='waiting'`, userID, id)
		if isUniqueViolation(err) {
			return ErrBotBusy
		}
		return err
	})
}

// HeartbeatQueuedMessage updates last_sign_of_life for an active taken queue entry and any linked job.
func (db *Database) HeartbeatQueuedMessage(ctx context.Context, userID, entryID, deviceID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		// The job before its message, as everything else that changes both.
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_jobs SET last_heartbeat_at=now(),updated_at=now()
			WHERE owner_user_id=$1 AND queue_entry_id=$2 AND device_id=$3 AND state IN ('running','waiting')`,
			userID, entryID, deviceID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE owner_queued_messages SET last_sign_of_life=now()
			WHERE owner_user_id=$1 AND id=$2 AND target_device_id=$3 AND state='taken'`, userID, entryID, deviceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrOwnerSyncNotFound
		}
		return nil
	})
}

// FinishQueuedMessage deletes a completed entry (releasing the Bot queue lock) or records a refusal. A computer that
// restarted may say a second time that one is done.
func (db *Database) FinishQueuedMessage(ctx context.Context, userID, deviceID, id, refusal string) error {
	err := db.changeQueued(ctx, userID, id, func(tx *sql.Tx, message QueuedMessage) error {
		if message.TargetDeviceID != deviceID {
			return ErrOwnerSyncForbidden
		}
		if refusal != "" {
			_, err := tx.ExecContext(ctx, `UPDATE owner_queued_messages SET state='refused',refusal=$3 WHERE owner_user_id=$1 AND id=$2`,
				userID, id, refusal)
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM owner_queued_messages WHERE owner_user_id=$1 AND id=$2`, userID, id)
		return err
	})
	if refusal == "" && errors.Is(err, ErrOwnerSyncNotFound) {
		return nil
	}
	return err
}

// StopWaitingQueuedMessage frees an ordinary chat's message at once. A Bot's work is stopped by its run.
func (db *Database) StopWaitingQueuedMessage(ctx context.Context, userID, entryID string) error {
	return db.changeQueued(ctx, userID, entryID, func(tx *sql.Tx, message QueuedMessage) error {
		if strings.HasPrefix(message.Op, "bot.") {
			return ErrNotForBots
		}
		if message.State == "waiting" {
			if _, err := tx.ExecContext(ctx, `UPDATE owner_queued_attachments SET message_id=NULL,created_at=now()
				WHERE owner_user_id=$1 AND message_id=$2`, userID, entryID); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM owner_queued_messages WHERE owner_user_id=$1 AND id=$2`, userID, entryID)
		return err
	})
}

// InterruptStaleBotJobs marks active jobs with no heartbeat before staleBefore as interrupted, ends their runs, and frees
// their taken queue entries. What such a job asked its owner stays open: its computer may still come back for the answer.
func (db *Database) InterruptStaleBotJobs(ctx context.Context, staleBefore time.Time) (int, error) {
	owners := []string{}
	if err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		owners, err = idsTx(ctx, tx, `SELECT owner_user_id FROM owner_bot_jobs WHERE state IN ('running','waiting')
				AND COALESCE(last_heartbeat_at, started_at, created_at) < $1
			UNION SELECT owner_user_id FROM owner_queued_messages WHERE state='taken' AND COALESCE(last_sign_of_life, created_at) < $1`, staleBefore.UTC())
		return err
	}); err != nil {
		return 0, err
	}
	interrupted, failures := 0, []error{}
	for _, userID := range owners {
		// One owner at a time, with the same locks as a stop.
		failures = append(failures, db.serviceTx(ctx, func(tx *sql.Tx) error {
			found, err := interruptStaleTx(ctx, tx, userID, staleBefore.UTC())
			interrupted += found
			return err
		}))
	}
	return interrupted, errors.Join(failures...)
}

func interruptStaleTx(ctx context.Context, tx *sql.Tx, userID string, staleBefore time.Time) (int, error) {
	if err := queueWithRunsLockTx(ctx, tx, userID); err != nil {
		return 0, err
	}
	jobIDs, queueIDs := []string{}, []string{}
	if err := eachRowTx(ctx, tx, func(rows *sql.Rows) error {
		var jobID, queueID string
		err := rows.Scan(&jobID, &queueID)
		jobIDs, queueIDs = append(jobIDs, jobID), append(queueIDs, queueID)
		return err
	}, `UPDATE owner_bot_jobs SET state='interrupted', stop_reason='`+lostJobReason+`', finished_at=now(), updated_at=now()
		WHERE owner_user_id=$1 AND state IN ('running','waiting') AND COALESCE(last_heartbeat_at, started_at, created_at) < $2
		RETURNING id, queue_entry_id`, userID, staleBefore); err != nil {
		return 0, err
	}
	if err := loseRunsTx(ctx, tx, jobIDs); err != nil {
		return 0, err
	}
	for _, id := range jobIDs {
		if err := tellJobStateTx(ctx, tx, userID, id); err != nil {
			return 0, err
		}
	}
	freed, err := idsTx(ctx, tx, `DELETE FROM owner_queued_messages WHERE owner_user_id=$1 AND state='taken'
			AND (id=ANY($2) OR COALESCE(last_sign_of_life, created_at) < $3) RETURNING session_id`, userID, pq.Array(queueIDs), staleBefore)
	if err != nil {
		return 0, err
	}
	for _, sessionID := range freed {
		if err := queueChangedTx(ctx, tx, userID, sessionID); err != nil {
			return 0, err
		}
	}
	return cmp.Or(len(jobIDs), len(freed)), nil
}

// OrderQueuedMessages puts a conversation's waiting messages in the given order.
func (db *Database) OrderQueuedMessages(ctx context.Context, userID, sessionID string, ids []string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := queueLockTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_queued_messages q SET "position"=place.at FROM (
				SELECT wanted.id,places.at FROM (SELECT id,row_number() OVER (ORDER BY n) AS n FROM unnest($3::text[]) WITH ORDINALITY AS w(id,n)
					JOIN owner_queued_messages m USING (id) WHERE m.owner_user_id=$1 AND m.session_id=$2 AND m.state='waiting') wanted
				JOIN (SELECT "position" AS at,row_number() OVER (ORDER BY "position") AS n FROM owner_queued_messages
					WHERE owner_user_id=$1 AND session_id=$2 AND state='waiting' AND id=ANY($3)) places USING (n)) place
			WHERE q.owner_user_id=$1 AND q.id=place.id`, userID, sessionID, pq.Array(ids)); err != nil {
			return err
		}
		return queueChangedTx(ctx, tx, userID, sessionID)
	})
}

// MoveQueuedMessage reassigns a waiting queued entry to a different confirmed computer with a fresh device proof.
func (db *Database) MoveQueuedMessage(ctx context.Context, userID, id, targetDeviceID, fromDeviceID, fromJKT, args, proof string) error {
	return db.changeQueued(ctx, userID, id, func(tx *sql.Tx, message QueuedMessage) error {
		if strings.HasPrefix(message.Op, "bot.") {
			return ErrNotForBots
		}
		if message.State != "waiting" {
			return ErrQueueTaken
		}
		_, err := tx.ExecContext(ctx, `UPDATE owner_queued_messages
			SET target_device_id=$3, from_device_id=$4, from_jkt=$5, args=$6, proof=$7, created_at=now()
			WHERE owner_user_id=$1 AND id=$2 AND state='waiting'`,
			userID, id, targetDeviceID, fromDeviceID, fromJKT, args, proof)
		return err
	})
}
