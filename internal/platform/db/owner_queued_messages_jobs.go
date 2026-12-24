package db

import (
	"cmp"
	"context"
	"database/sql"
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
// at most one 'taken' entry per Bot across all devices, while entries for other offline devices step aside.
func (db *Database) TakeQueuedMessage(ctx context.Context, userID, deviceID, id string) error {
	return db.changeQueued(ctx, userID, id, func(tx *sql.Tx, message QueuedMessage) error {
		if message.TargetDeviceID != deviceID || message.State == "refused" {
			return ErrOwnerSyncForbidden
		}
		if message.State == "taken" {
			return ErrQueueTaken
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
		res, err := tx.ExecContext(ctx, `UPDATE owner_queued_messages SET last_sign_of_life=now()
			WHERE owner_user_id=$1 AND id=$2 AND target_device_id=$3 AND state='taken'`, userID, entryID, deviceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrOwnerSyncNotFound
		}
		_, err = tx.ExecContext(ctx, `UPDATE owner_bot_jobs SET last_heartbeat_at=now(),updated_at=now()
			WHERE owner_user_id=$1 AND queue_entry_id=$2 AND device_id=$3 AND state IN ('running','waiting')`,
			userID, entryID, deviceID)
		return err
	})
}

// FinishQueuedMessage deletes a completed entry (releasing the Bot queue lock) or records a refusal.
func (db *Database) FinishQueuedMessage(ctx context.Context, userID, deviceID, id, refusal string) error {
	return db.changeQueued(ctx, userID, id, func(tx *sql.Tx, message QueuedMessage) error {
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
}

// StopWaitingQueuedMessage frees a stuck/vanished taken or waiting entry immediately on owner request.
func (db *Database) StopWaitingQueuedMessage(ctx context.Context, userID, entryID string) error {
	return db.changeQueued(ctx, userID, entryID, func(tx *sql.Tx, message QueuedMessage) error {
		rows, err := tx.QueryContext(ctx, `UPDATE owner_bot_jobs
			SET state='stopped', stop_reason='stopped_by_owner', finished_at=now(), updated_at=now()
			WHERE owner_user_id=$1 AND queue_entry_id=$2 AND state IN ('queued','running','waiting')
			RETURNING id`, userID, entryID)
		if err != nil {
			return err
		}
		jobIDs := []string{}
		for rows.Next() {
			var jid string
			if err := rows.Scan(&jid); err != nil {
				rows.Close()
				return err
			}
			jobIDs = append(jobIDs, jid)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if len(jobIDs) > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_run_passes SET revoked_at=now()
				WHERE owner_user_id=$1 AND job_id=ANY($2) AND revoked_at IS NULL`, userID, pq.Array(jobIDs)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_questions SET state='canceled', answered_at=now()
				WHERE owner_user_id=$1 AND job_id=ANY($2) AND state='pending'`, userID, pq.Array(jobIDs)); err != nil {
				return err
			}
		}
		if message.State == "waiting" {
			if _, err := tx.ExecContext(ctx, `UPDATE owner_queued_attachments SET message_id=NULL,created_at=now()
				WHERE owner_user_id=$1 AND message_id=$2`, userID, entryID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM owner_queued_messages WHERE owner_user_id=$1 AND id=$2`, userID, entryID)
		return err
	})
}

// InterruptStaleBotJobs marks active jobs with no heartbeat before staleBefore as interrupted,
// revokes their run passes, and frees their taken queue entries.
func (db *Database) InterruptStaleBotJobs(ctx context.Context, staleBefore time.Time) (int, error) {
	interrupted := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `UPDATE owner_bot_jobs
			SET state='interrupted', stop_reason='device_vanished', finished_at=now(), updated_at=now()
			WHERE state IN ('running','waiting')
			  AND COALESCE(last_heartbeat_at, started_at, created_at) < $1
			RETURNING id, owner_user_id, queue_entry_id`, staleBefore.UTC())
		if err != nil {
			return err
		}
		jobIDs, queueIDs := []string{}, []string{}
		users := map[string]bool{}
		for rows.Next() {
			var jid, uid, qid string
			if err := rows.Scan(&jid, &uid, &qid); err != nil {
				rows.Close()
				return err
			}
			jobIDs = append(jobIDs, jid)
			users[uid] = true
			if qid != "" {
				queueIDs = append(queueIDs, qid)
			}
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		interrupted = len(jobIDs)
		if len(jobIDs) > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_run_passes SET revoked_at=now()
				WHERE job_id=ANY($1) AND revoked_at IS NULL`, pq.Array(jobIDs)); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE owner_bot_questions SET state='timed_out', answered_at=now()
				WHERE job_id=ANY($1) AND state='pending'`, pq.Array(jobIDs)); err != nil {
				return err
			}
		}
		freedRows, err := tx.QueryContext(ctx, `DELETE FROM owner_queued_messages
			WHERE state='taken' AND (id=ANY($1) OR COALESCE(last_sign_of_life, created_at) < $2)
			RETURNING owner_user_id, session_id`, pq.Array(queueIDs), staleBefore.UTC())
		if err != nil {
			return err
		}
		notified := []AccountEvent{}
		for freedRows.Next() {
			var uid, sid string
			if err := freedRows.Scan(&uid, &sid); err != nil {
				freedRows.Close()
				return err
			}
			notified = append(notified, AccountEvent{UserID: uid, Topic: AccountTopicQueue, ID: sid})
			if !users[uid] {
				interrupted++
			}
		}
		if err := cmp.Or(freedRows.Err(), freedRows.Close()); err != nil {
			return err
		}
		for _, ev := range notified {
			if err := notifyAccountEventTx(ctx, tx, ev); err != nil {
				return err
			}
		}
		return nil
	})
	return interrupted, err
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
