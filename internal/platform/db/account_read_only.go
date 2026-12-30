package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var ErrAccountClosing = errors.New("account_closing")

type AccountClosingError struct{ DeleteAt time.Time }

func (e AccountClosingError) Error() string        { return "account_closing" }
func (e AccountClosingError) Is(target error) bool { return target == ErrAccountClosing }

func (db *Database) ClosingAccounts(ctx context.Context) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT c.user_id,c.delete_at FROM `+closingAccounts)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var at time.Time
			if err := rows.Scan(&id, &at); err != nil {
				return err
			}
			out[id] = at.UTC()
		}
		return rows.Err()
	})
	return out, err
}
