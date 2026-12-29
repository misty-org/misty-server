package db

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

const day = 24 * time.Hour

// oldBotHistory is what a Bot leaves behind that is let go after a while. Nothing that is still open, or that a run may
// still need, is among it.
var oldBotHistory = []struct {
	name, rows string
	kept       time.Duration
}{
	{"bot-questions", `owner_bot_questions WHERE created_at<$1 AND state<>'pending'
		AND NOT EXISTS (SELECT 1 FROM owner_runs r WHERE r.id=owner_bot_questions.run_id)`, 30 * day},
	{"bot-exchanges", `owner_bot_exchanges WHERE created_at<$1 AND NOT ` + openExchangeSQL, 90 * day},
	{"automation-runs", `owner_bot_automation_runs WHERE started_at<$1 AND state NOT IN ('waiting','running')`, 90 * day},
	{"bot-jobs", `owner_bot_jobs WHERE created_at<$1 AND finished_at<$1 AND state NOT IN ('queued','running','waiting')
		AND NOT EXISTS (SELECT 1 FROM owner_runs r WHERE r.id=owner_bot_jobs.id)`, 365 * day},
	{"bot-usage", `owner_bot_usage_daily WHERE day_key<to_char($1::timestamptz AT TIME ZONE 'UTC','YYYY-MM-DD')`, 400 * day},
	{"bot-audit-log", `owner_bot_audit_log WHERE created_at<$1`, 366 * day},
}

// BotHistory names what PurgeBotHistory can let go of.
func BotHistory() []string {
	names := make([]string, len(oldBotHistory))
	for at, old := range oldBotHistory {
		names[at] = old.name
	}
	return names
}

// PurgeBotHistory lets go of up to limit old rows of one kind.
func (db *Database) PurgeBotHistory(ctx context.Context, name string, now time.Time, limit int) (int, error) {
	gone := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		for _, old := range oldBotHistory {
			if old.name != name {
				continue
			}
			table := old.rows[:strings.IndexByte(old.rows, ' ')]
			result, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE ctid=ANY(ARRAY(SELECT ctid FROM `+old.rows+` LIMIT $2 FOR UPDATE SKIP LOCKED))`,
				now.Add(-old.kept), limit)
			if err != nil {
				return err
			}
			deleted, err := result.RowsAffected()
			gone += int(deleted)
			return err
		}
		return ErrOwnerSyncInvalid
	})
	return gone, err
}
