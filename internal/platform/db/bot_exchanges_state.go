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

const openExchangeSQL = `state IN ('pending_approval','queued','running')`

// exchangeSteps are the states of an exchange in the order they come. The last ones are for good.
var exchangeSteps = map[string]int{"pending_approval": 1, "queued": 2, "running": 3, "completed": 4, "refused": 4, "expired": 4, "canceled": 4}

const exchangeOver = 4

func exchangeTx(ctx context.Context, tx *sql.Tx, userID, exchangeID string) (*OwnerBotExchange, error) {
	exchange, err := scanOwnerBotExchange(tx.QueryRowContext(ctx, `SELECT `+ownerBotExchangeColumns+`
		FROM owner_bot_exchanges WHERE id = $1 AND owner_user_id = $2 FOR UPDATE`, exchangeID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOwnerSyncNotFound
	}
	return exchange, err
}

// exchangeOfJobTx finds what another Bot asked for behind a job: the exchange that names it, or the one of the message
// it was made from. A computer names a job after the message.
func exchangeOfJobTx(ctx context.Context, tx *sql.Tx, userID, jobID, queueID string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM owner_bot_exchanges WHERE owner_user_id=$1 AND to_job_id=$2
		UNION ALL SELECT exchange_id FROM owner_queued_messages WHERE owner_user_id=$1 AND op='bot.delegate' AND exchange_id<>''
			AND (id=$3 OR right($2,char_length(id))=id)
		LIMIT 1`, userID, jobID, queueID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// requireQueuedExchangeTx holds while an exchange waits for its Bot's computer.
func requireQueuedExchangeTx(ctx context.Context, tx *sql.Tx, userID, exchangeID string) error {
	exchange, err := exchangeTx(ctx, tx, userID, exchangeID)
	if err != nil {
		return err
	}
	if exchange.State != "queued" || !exchange.ExpiresAt.After(time.Now()) {
		return ErrExchangeNotOpen
	}
	return nil
}

// startExchangeTx says which job works on an exchange.
func startExchangeTx(ctx context.Context, tx *sql.Tx, userID, exchangeID, jobID string) error {
	changed, err := idsTx(ctx, tx, `UPDATE owner_bot_exchanges SET state='running',to_job_id=$3
		WHERE id=$1 AND owner_user_id=$2 AND state IN ('queued','running') AND (state<>'running' OR to_job_id<>$3) RETURNING id`, exchangeID, userID, jobID)
	if err != nil {
		return err
	}
	return tellExchangesTx(ctx, tx, userID, changed)
}

func tellExchangesTx(ctx context.Context, tx *sql.Tx, userID string, ids []string) error {
	for _, id := range ids {
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBotExchange, ID: id}); err != nil {
			return err
		}
	}
	return nil
}

// closeExchangesTx ends the open ones among some of one owner's exchanges, and takes back what still waits for a
// computer to start on it. where counts its own arguments from $2.
func closeExchangesTx(ctx context.Context, tx *sql.Tx, userID, state, where string, args ...any) error {
	closed, err := idsTx(ctx, tx, `UPDATE owner_bot_exchanges SET state=$1,finished_at=now()
		WHERE `+openExchangeSQL+` AND `+where+` RETURNING id`, append([]any{state}, args...)...)
	if err != nil {
		return err
	}
	return cmp.Or(dropDelegatesTx(ctx, tx, userID, closed), tellExchangesTx(ctx, tx, userID, closed))
}

func dropDelegatesTx(ctx context.Context, tx *sql.Tx, userID string, exchangeIDs []string) error {
	if len(exchangeIDs) == 0 {
		return nil
	}
	if err := queueLockTx(ctx, tx, userID); err != nil {
		return err
	}
	conversations, err := idsTx(ctx, tx, `DELETE FROM owner_queued_messages WHERE owner_user_id=$1 AND exchange_id=ANY($2)
		AND op='bot.delegate' AND state='waiting' RETURNING session_id`, userID, pq.Array(exchangeIDs))
	if err != nil {
		return err
	}
	for _, id := range conversations {
		if err := queueChangedTx(ctx, tx, userID, id); err != nil {
			return err
		}
	}
	return nil
}

// UpdateBotExchange moves an exchange on. Its states only go forward, and one that is over stays as it ended: saying the
// same end again changes nothing, and anything else is refused.
func (db *Database) UpdateBotExchange(ctx context.Context, userID, exchangeID string, in UpdateBotExchangeInput) (*OwnerBotExchange, error) {
	exchangeID = strings.TrimSpace(exchangeID)
	if exchangeID == "" || (in.State != "" && exchangeSteps[in.State] == 0) {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBotExchange
	var refused error
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
			return err
		}
		cur, err := exchangeTx(ctx, tx, userID, exchangeID)
		if err != nil {
			return err
		}
		out = cur
		state := cmp.Or(in.State, cur.State)
		if exchangeSteps[cur.State] == exchangeOver {
			if state != cur.State {
				refused = ErrExchangeNotOpen
			}
			return nil
		}
		if exchangeSteps[state] < exchangeSteps[cur.State] {
			return ErrOwnerSyncConflict
		}
		if in.ByRun && cur.State == "pending_approval" && state != cur.State && state != "canceled" {
			return ErrOwnerSyncForbidden
		}
		// It ran out before any computer started on it.
		if cur.State != "running" && state != cur.State && exchangeSteps[state] < exchangeOver && !cur.ExpiresAt.After(time.Now()) {
			refused = ErrExchangeNotOpen
			if err := closeExchangesTx(ctx, tx, userID, "expired", `id=$2`, exchangeID); err != nil {
				return err
			}
			out, err = exchangeTx(ctx, tx, userID, exchangeID)
			return err
		}
		out, err = saveExchangeTx(ctx, tx, cur, state, in)
		if err != nil {
			return err
		}
		if exchangeSteps[state] == exchangeOver {
			if err := dropDelegatesTx(ctx, tx, userID, []string{exchangeID}); err != nil {
				return err
			}
		}
		return tellExchangesTx(ctx, tx, userID, []string{exchangeID})
	})
	return out, cmp.Or(err, refused)
}

func saveExchangeTx(ctx context.Context, tx *sql.Tx, cur *OwnerBotExchange, state string, in UpdateBotExchangeInput) (*OwnerBotExchange, error) {
	next := *cur
	if in.ToJobID != nil {
		if id := strings.TrimSpace(*in.ToJobID); id != "" && cur.ToJobID != "" && id != cur.ToJobID {
			return nil, ErrOwnerSyncConflict
		} else if id != "" {
			next.ToJobID = id
		}
	}
	if in.Response != nil {
		next.Response = *in.Response
	}
	if in.WorkingSeconds != nil && *in.WorkingSeconds >= 0 {
		next.WorkingSeconds = *in.WorkingSeconds
	}
	if in.CostCents != nil && *in.CostCents >= 0 {
		next.CostCents = *in.CostCents
	}
	if in.QuestionID != nil {
		next.QuestionID = strings.TrimSpace(*in.QuestionID)
	}
	next.TaintPrivate = cur.TaintPrivate || (in.TaintPrivate != nil && *in.TaintPrivate)
	next.TaintOutside = cur.TaintOutside || (in.TaintOutside != nil && *in.TaintOutside)
	sources, ok := moreSources(cur.TaintSources, in.TaintSources)
	if !ok {
		return nil, ErrOwnerSyncInvalid
	}
	next.TaintSources = sources
	return scanOwnerBotExchange(tx.QueryRowContext(ctx, `
		UPDATE owner_bot_exchanges
		SET state = $2, to_job_id = $3, response = $4, working_seconds = $5, cost_cents = $6,
			question_id = $7, taint_private = $8, taint_outside = $9, taint_sources = $10::jsonb,
			finished_at = CASE WHEN $11 THEN now() END
		WHERE id = $1
		RETURNING `+ownerBotExchangeColumns,
		cur.ID, state, next.ToJobID, next.Response, next.WorkingSeconds, next.CostCents,
		next.QuestionID, next.TaintPrivate, next.TaintOutside, string(next.TaintSources), exchangeSteps[state] == exchangeOver))
}

// ExpireBotExchanges ends what no Bot started on in time. One a Bot is working on goes on for as long as the job does.
func (db *Database) ExpireBotExchanges(ctx context.Context, now time.Time) (int, error) {
	const late = `expires_at<=$2 AND (state<>'running' OR NOT EXISTS (SELECT 1 FROM owner_bot_jobs j
		WHERE j.id=owner_bot_exchanges.to_job_id AND j.state IN ('queued','running','waiting')))`
	owners := []string{}
	if err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		owners, err = idsTx(ctx, tx, `SELECT DISTINCT owner_user_id FROM owner_bot_exchanges WHERE state<>$1 AND `+openExchangeSQL+` AND `+late, "expired", now)
		return err
	}); err != nil {
		return 0, err
	}
	failures := []error{}
	for _, userID := range owners {
		failures = append(failures, db.serviceTx(ctx, func(tx *sql.Tx) error {
			if err := lockTx(ctx, tx, "runs:"+userID); err != nil {
				return err
			}
			return closeExchangesTx(ctx, tx, userID, "expired", late+` AND owner_user_id=$3`, now, userID)
		}))
	}
	return len(owners), errors.Join(failures...)
}
