package db

import (
	"context"
	"database/sql"
)

func (db *Database) ActiveUploadReservations(ctx context.Context) (int64, error) {
	var count int64
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM space_upload_reservations WHERE state='active'`).Scan(&count)
	})
	return count, err
}

func (db *Database) ActiveUserCount(ctx context.Context) (int64, error) {
	var count int64
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx,
			`SELECT COUNT(DISTINCT user_id) FROM sessions WHERE expires_at>NOW()`).Scan(&count)
	})
	return count, err
}
