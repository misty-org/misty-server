package db

import (
	"context"
	"database/sql"
)

func (db *Database) DueSpacePurges(ctx context.Context, limit int) ([]string, error) {
	if limit < 1 || limit > 100 {
		limit = 10
	}
	ids := []string{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM spaces WHERE lifecycle_state='pending_deletion'
			AND permanent_delete_after<=NOW() ORDER BY permanent_delete_after LIMIT $1`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

func spacePurgeIDsTx(ctx context.Context, tx *sql.Tx, query, spaceID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (db *Database) SpacePurgeObjectKeys(ctx context.Context, spaceID string) ([]string, error) {
	keys := []string{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		keys, err = spacePurgeIDsTx(ctx, tx, `SELECT b.r2_object_key FROM library_blobs b JOIN spaces s ON s.id=b.space_id
			WHERE s.id=$1 AND s.lifecycle_state='pending_deletion'
			UNION SELECT u.object_key FROM space_library_uploads u JOIN spaces s ON s.id=u.space_id
			WHERE s.id=$1 AND s.lifecycle_state='pending_deletion'
			UNION SELECT 'avatars/space-'||s.id FROM spaces s
			WHERE s.id=$1 AND s.lifecycle_state='pending_deletion' AND s.avatar_version>0`, spaceID)
		return err
	})
	return keys, err
}

func (db *Database) DeleteSpaceData(ctx context.Context, spaceID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		var deleting bool
		err := tx.QueryRowContext(ctx, `SELECT TRUE FROM spaces WHERE id=$1 AND lifecycle_state='pending_deletion' FOR UPDATE`, spaceID).Scan(&deleting)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_artifacts WHERE space_id=$1`, spaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM spaces WHERE id=$1`, spaceID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM library_blobs WHERE space_id=$1`, spaceID)
		return err
	})
}
