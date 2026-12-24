package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (db *Database) PutFileTransferRoute(ctx context.Context, transferID, ownerURL string, expiresAt time.Time) error {
	if transferID == "" || ownerURL == "" {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO file_transfer_routes(transfer_id, owner_url, expires_at)
			VALUES($1, $2, $3)
			ON CONFLICT (transfer_id) DO UPDATE SET owner_url=EXCLUDED.owner_url, expires_at=EXCLUDED.expires_at`,
			transferID, ownerURL, expiresAt.UTC())
		return err
	})
}

func (db *Database) FileTransferRouteOwner(ctx context.Context, transferID string) (string, bool, error) {
	if transferID == "" {
		return "", false, nil
	}
	var ownerURL string
	found := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT owner_url FROM file_transfer_routes
			WHERE transfer_id=$1 AND expires_at > NOW()`, transferID).Scan(&ownerURL)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return nil
	})
	return ownerURL, found, err
}

func (db *Database) DeleteFileTransferRoute(ctx context.Context, transferID string) error {
	if transferID == "" {
		return nil
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM file_transfer_routes WHERE transfer_id=$1`, transferID)
		return err
	})
}

func (db *Database) PurgeExpiredFileTransferRoutes(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 500
	}
	var deleted int
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `WITH doomed AS (
			SELECT transfer_id FROM file_transfer_routes
			WHERE expires_at <= NOW()
			ORDER BY expires_at
			LIMIT $1
		)
		DELETE FROM file_transfer_routes WHERE transfer_id IN (SELECT transfer_id FROM doomed)`, limit)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deleted = int(n)
		return nil
	})
	return deleted, err
}
