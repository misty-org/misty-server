package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/lib/pq"
)

const (
	settledReportRetention = 90 * 24 * time.Hour
	reportRetention        = 365 * 24 * time.Hour
)

// PurgeExpiredReports deletes reports 90 days after they are settled, and any report after a year.
func (db *Database) PurgeExpiredReports(ctx context.Context, limit int) (int, error) {
	var purged int
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		var err error
		purged, err = purgeReportsTx(ctx, tx, `r.settled_at<=$1 OR r.created_at<=$2 ORDER BY r.seq LIMIT $3 FOR UPDATE SKIP LOCKED`,
			now.Add(-settledReportRetention), now.Add(-reportRetention), min(max(limit, 1), 500))
		return err
	})
	return purged, err
}

// purgeAccountReportsTx deletes the reports about a deleted account. Reports it made stay for the
// people reviewing them, without its name or its note.
func purgeAccountReportsTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := purgeReportsTx(ctx, tx, `r.reported_user_id=$1 FOR UPDATE`, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_reports SET reporter_user_id=NULL,note='' WHERE reporter_user_id=$1`, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_reports SET settled_by_user_id=NULL WHERE settled_by_user_id=$1`, userID)
	return err
}

func purgeReportsTx(ctx context.Context, tx *sql.Tx, where string, args ...any) (int, error) {
	ids, err := idsTx(ctx, tx, `SELECT r.id FROM space_reports r WHERE `+where, args...)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	blobs, err := idsTx(ctx, tx, `SELECT DISTINCT blob_id FROM space_report_files WHERE report_id=ANY($1) ORDER BY blob_id`, pq.Array(ids))
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM space_reports WHERE id=ANY($1)`, pq.Array(ids)); err != nil {
		return 0, err
	}
	_, err = retireLibraryBlobsIfUnusedTx(ctx, tx, blobs)
	return len(ids), err
}
