package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (db *Database) NextWorkerDelay(ctx context.Context, queue string) (time.Duration, bool, error) {
	var deadline string
	switch queue {
	case "abuse-retention":
		deadline = `SELECT min(blocked_until)+interval '1 day' FROM abuse_blocks`
	case "account-deletion":
		deadline = accountDeletionWorkerDeadline
	case "push":
		deadline = pushWorkerDeadline
	case "sign-in-keys":
		deadline = signInKeyWorkerDeadline
	default:
		return 0, false, errors.New("unknown worker queue")
	}
	var seconds sql.NullFloat64
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXTRACT(EPOCH FROM ((`+deadline+`)-clock_timestamp()))`).Scan(&seconds)
	})
	if err != nil || !seconds.Valid {
		return 0, false, err
	}
	delay := time.Duration(max(0, min(seconds.Float64, 365*24*3600)) * float64(time.Second))
	return delay, true, nil
}
