package db

import (
	"context"
	"database/sql"
)

type StorageUsageDimension struct {
	UsedBytes     int64 `json:"used_bytes"`
	ReservedBytes int64 `json:"reserved_bytes"`
}

type OwnerStorageUsage struct {
	OwnerUserID   string                   `json:"owner_user_id,omitempty"`
	UserID        string                   `json:"user_id,omitempty"`
	UsedBytes     int64                    `json:"used_bytes"`
	ReservedBytes int64                    `json:"reserved_bytes"`
	Version       int64                    `json:"version"`
	Spaces        []OwnerSpaceStorageUsage `json:"spaces"`
	Personal      StorageUsageDimension    `json:"personal"`
}

type OwnerSpaceStorageUsage struct {
	SpaceID       string `json:"space_id"`
	Name          string `json:"name"`
	UsedBytes     int64  `json:"used_bytes"`
	ReservedBytes int64  `json:"reserved_bytes"`
}

func personalStorageUsageTx(ctx context.Context, tx *sql.Tx, userID string) (OwnerStorageUsage, error) {
	measured, err := accountStorageTx(ctx, tx, userID)
	if err != nil {
		return OwnerStorageUsage{}, err
	}
	return OwnerStorageUsage{OwnerUserID: userID, UserID: userID, Version: 1, Spaces: []OwnerSpaceStorageUsage{},
		UsedBytes: measured.UsedBytes, ReservedBytes: measured.ReservedBytes, Personal: measured}, nil
}

func (db *Database) OwnerStorageUsage(ctx context.Context, userID string) (*OwnerStorageUsage, error) {
	var out OwnerStorageUsage
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = personalStorageUsageTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `WITH mine AS (
				SELECT space_id,byte_size AS used,0 AS reserved FROM space_message_attachments WHERE uploader_user_id=$1 AND lifecycle_state IN ('ready','recovery')
				UNION ALL SELECT space_id,byte_size,0 FROM space_artifact_versions WHERE saved_by_user_id=$1
				UNION ALL SELECT space_id,0,requested_byte_size FROM space_library_uploads WHERE user_id=$1 AND `+uploadUnderWaySQL+`)
			SELECT s.id,s.name,sum(mine.used),sum(mine.reserved) FROM mine JOIN spaces s ON s.id=mine.space_id AND s.lifecycle_state='active'
			GROUP BY s.id ORDER BY s.created_at`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item OwnerSpaceStorageUsage
			if err := rows.Scan(&item.SpaceID, &item.Name, &item.UsedBytes, &item.ReservedBytes); err != nil {
				return err
			}
			out.Spaces = append(out.Spaces, item)
		}
		return rows.Err()
	})
	return &out, err
}
