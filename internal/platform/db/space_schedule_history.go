package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// The schedule creates a fresh thread per dispatch. Only the original queue
// nonce and replies to its own message can affect this row. Later conversations
// in the same thread cannot turn a removed or stopped request into a success.
type ScheduleAttempt struct {
	ID          string    `json:"id"`
	ThreadID    string    `json:"thread_id,omitempty"`
	ChannelID   string    `json:"channel_id"`
	Automatic   bool      `json:"automatic"`
	AttemptedAt time.Time `json:"attempted_at"`
	Status      string    `json:"status"`
}

var ErrScheduleAttemptNotRunning = errors.New("schedule attempt is not running")

// Use the same source of truth for the list and the exact attempt at mutation
// time. The latter must not depend on a page limit or a cached UI status.
const scheduleAttemptSelect = `
SELECT a.id,COALESCE(t.id,''),a.channel_id,a.automatic,a.attempted_at,
CASE
  WHEN a.canceled_at IS NOT NULL THEN 'canceled'
  WHEN NOT a.queued THEN 'failed'
  WHEN t.id IS NULL THEN 'unavailable'
  WHEN q.target_refused IS NOT NULL THEN 'blocked'
  WHEN q.id IS NOT NULL THEN 'queued'
  WHEN m.id IS NULL THEN 'removed'
  WHEN m.stopped_by IS NOT NULL OR l.stopped_by IS NOT NULL THEN 'stopped'
  WHEN l.message_id IS NOT NULL THEN 'running'
  WHEN EXISTS(SELECT 1 FROM space_agent_messages reply WHERE reply.thread_id=t.id AND reply.kind='agent' AND reply.reply_to=m.id) THEN 'replied'
  ELSE 'sent'
END
FROM space_schedule_attempts a
LEFT JOIN space_agent_threads t ON t.id=a.thread_id AND t.space_id=$3 AND t.channel_id=a.channel_id AND t.maker_user_id=$4
LEFT JOIN space_agent_queue q ON q.thread_id=t.id AND q.sender_user_id=$4 AND q.client_nonce=a.id
LEFT JOIN space_agent_messages m ON m.thread_id=t.id AND m.sender_user_id=$4 AND m.client_nonce=a.id AND m.kind='person'
LEFT JOIN space_agent_leases l ON l.thread_id=t.id AND l.message_id=m.id
WHERE a.schedule_id=$1 AND a.channel_id=$2`

func scheduleHistoryOwnerTx(ctx context.Context, tx *sql.Tx, userID, spaceID, scheduleID, version string) (SpaceSchedule, error) {
	if _, err := spaceMemberTx(ctx, tx, spaceID, userID); err != nil {
		return SpaceSchedule{}, err
	}
	schedule, err := readScheduleConfig(tx.QueryRowContext(ctx, scheduleConfigSelect+
		"WHERE id=$1 AND space_id=$2 AND created_by=$3 FOR SHARE", scheduleID, spaceID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return SpaceSchedule{}, ErrSpaceNotFound
	}
	if err != nil {
		return SpaceSchedule{}, err
	}
	if version != "" && version != schedule.configVersion() {
		return SpaceSchedule{}, ErrScheduleChanged
	}
	if _, err := agentChannelTx(ctx, tx, userID, spaceID, schedule.ConversationID); err != nil {
		return SpaceSchedule{}, err
	}
	return schedule, nil
}

type scheduleAttemptScanner interface{ Scan(...any) error }

func scanScheduleAttempt(row scheduleAttemptScanner) (ScheduleAttempt, error) {
	var item ScheduleAttempt
	err := row.Scan(&item.ID, &item.ThreadID, &item.ChannelID, &item.Automatic, &item.AttemptedAt, &item.Status)
	return item, err
}

// The existing unpaged reader keeps its 50-row response and optional
// If-Match. Paged clients review one revision and may request a single
// attempt independent of its age or which pages remain in the desktop.
type ScheduleHistoryPage struct {
	Runs   []ScheduleAttempt `json:"runs"`
	Before string            `json:"before,omitempty"`
}

func (db *Database) SpaceScheduleHistory(ctx context.Context, userID, spaceID, scheduleID, version string) ([]ScheduleAttempt, error) {
	page, err := db.readScheduleHistory(ctx, userID, spaceID, scheduleID, version, "", "", 50)
	return page.Runs, err
}

func (db *Database) SpaceScheduleHistoryPage(ctx context.Context, userID, spaceID, scheduleID, version, before, attempt string) (ScheduleHistoryPage, error) {
	if version == "" {
		return ScheduleHistoryPage{}, ErrScheduleChanged
	}
	if len(before) > 128 || len(attempt) > 128 || before != "" && attempt != "" {
		return ScheduleHistoryPage{}, ErrSpaceInvalid
	}
	return db.readScheduleHistory(ctx, userID, spaceID, scheduleID, version, before, attempt, 100)
}

func (db *Database) readScheduleHistory(ctx context.Context, userID, spaceID, scheduleID, version, before, attempt string, limit int) (ScheduleHistoryPage, error) {
	page := ScheduleHistoryPage{Runs: []ScheduleAttempt{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		schedule, err := scheduleHistoryOwnerTx(ctx, tx, userID, spaceID, scheduleID, version)
		if err != nil {
			return err
		}
		// Use the cursor's database timestamp without a browser precision
		// round trip. Both sides of the pair are scoped to this exact channel.
		rows, err := tx.QueryContext(ctx, scheduleAttemptSelect+`
			AND ($5='' OR (a.attempted_at,a.id)<(
				SELECT cursor_row.attempted_at,cursor_row.id
				FROM space_schedule_attempts cursor_row
				WHERE cursor_row.id=$5 AND cursor_row.schedule_id=$1 AND cursor_row.channel_id=$2
			))
			AND ($6='' OR a.id=$6)
			ORDER BY a.attempted_at DESC,a.id DESC LIMIT $7`,
			scheduleID, schedule.ConversationID, spaceID, userID, before, attempt, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanScheduleAttempt(rows)
			if err != nil {
				return err
			}
			page.Runs = append(page.Runs, item)
		}
		return rows.Err()
	})
	if err != nil {
		return ScheduleHistoryPage{}, err
	}
	if len(page.Runs) > limit {
		page.Runs = page.Runs[:limit]
		page.Before = page.Runs[limit-1].ID
	}
	return page, nil
}

func endScheduleWatch(item ScheduleAttempt) (ScheduleAttempt, error) {
	if item.Status != "running" || item.ID == "" || item.ThreadID == "" || item.ChannelID == "" {
		return ScheduleAttempt{}, ErrScheduleAttemptNotRunning
	}
	item.Status = "canceled"
	return item, nil
}

// CancelSpaceScheduleAttempt mirrors Orca's automation-run-cancel.ts semantics.
// This only closes the owner's monitor. The agent can still finish, reply and
// release its lease normally. Further dispatches use the unchanged schedule.
func (db *Database) CancelSpaceScheduleAttempt(ctx context.Context, userID, spaceID, scheduleID, attemptID, version string) (ScheduleAttempt, error) {
	if version == "" {
		return ScheduleAttempt{}, ErrScheduleChanged
	}
	var canceled ScheduleAttempt
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		schedule, err := scheduleHistoryOwnerTx(ctx, tx, userID, spaceID, scheduleID, version)
		if err != nil {
			return err
		}
		// Claim, reply, stop and release serialize on the thread. Take that
		// same lock before computing status so a completed reply wins a race.
		var threadID string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(thread_id,'') FROM space_schedule_attempts
            WHERE id=$1 AND schedule_id=$2 AND channel_id=$3`, attemptID, scheduleID, schedule.ConversationID).Scan(&threadID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if threadID == "" {
			return ErrScheduleAttemptNotRunning
		}
		_, thread, err := agentThreadAccessTx(ctx, tx, userID, spaceID, schedule.ConversationID, threadID, true)
		if err != nil {
			return err
		}
		if thread.makerID != userID {
			return ErrSpaceNotFound
		}
		item, err := scanScheduleAttempt(tx.QueryRowContext(ctx, scheduleAttemptSelect+
			" AND a.id=$5 AND a.thread_id=$6 FOR UPDATE OF a", scheduleID, schedule.ConversationID, spaceID, userID, attemptID, threadID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		canceled, err = endScheduleWatch(item)
		if err != nil {
			return err
		}
		var marked string
		err = tx.QueryRowContext(ctx, `UPDATE space_schedule_attempts SET canceled_at=clock_timestamp()
            WHERE id=$1 AND schedule_id=$2 AND channel_id=$3 AND thread_id=$4 AND canceled_at IS NULL
            RETURNING id`, attemptID, scheduleID, schedule.ConversationID, threadID).Scan(&marked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrScheduleAttemptNotRunning
		}
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return ScheduleAttempt{}, err
	}
	return canceled, nil
}
