package db

import (
	"context"
	"database/sql"
	"time"
)

func usagePeriodStartTx(ctx context.Context, tx *sql.Tx, userID string) (time.Time, error) {
	var start time.Time
	err := tx.QueryRowContext(ctx, `SELECT misty_usage_period((SELECT period_anchor FROM account_controls WHERE user_id=$1), now())::timestamp AT TIME ZONE 'UTC'`,
		userID).Scan(&start)
	return start, err
}

func fillAccountMeteringTx(ctx context.Context, tx *sql.Tx, userID string, use *AccountUse) error {
	start, err := usagePeriodStartTx(ctx, tx, userID)
	if err != nil {
		return err
	}
	use.CallSeconds, err = callSecondsTx(ctx, tx, userID, start)
	return err
}

func (db *Database) AccountUsage(ctx context.Context, userID string) (AccountUse, error) {
	account, err := db.OperatorAccountByID(ctx, userID)
	return account.Usage, err
}
