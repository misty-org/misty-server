package db

import (
	"context"
	"database/sql"
)

// uploadUnderWaySQL is true for an upload that holds room until it lands, is refused or runs out.
const uploadUnderWaySQL = `state IN ('initiated','uploading','uploaded_unverified','quarantined','scanning','processing')`

type storageUsageState struct {
	Personal StorageUsageDimension
	Space    StorageUsageDimension
}

func lockAccountStorageTx(ctx context.Context, tx *sql.Tx, user string) error {
	return lockTx(ctx, tx, "storage-personal:"+user)
}

func accountStorageTx(ctx context.Context, tx *sql.Tx, user string) (StorageUsageDimension, error) {
	var out StorageUsageDimension
	var messages int64
	err := tx.QueryRowContext(ctx, `SELECT
 COALESCE((SELECT sum(byte_size) FROM space_message_attachments WHERE uploader_user_id=$1 AND lifecycle_state IN ('ready','recovery')),0)
 +COALESCE((SELECT sum(byte_size) FROM space_artifact_versions WHERE saved_by_user_id=$1),0),
 COALESCE((SELECT sum(requested_byte_size) FROM space_library_uploads WHERE user_id=$1 AND `+uploadUnderWaySQL+`),0),
 COALESCE((SELECT message_bytes FROM account_totals WHERE user_id=$1),0)`, user).Scan(&out.UsedBytes, &out.ReservedBytes, &messages)
	out.UsedBytes += messages
	return out, err
}

func storageUsageStateTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) (storageUsageState, error) {
	personal, err := accountStorageTx(ctx, tx, userID)
	if err != nil {
		return storageUsageState{}, err
	}
	var space StorageUsageDimension
	err = tx.QueryRowContext(ctx, `SELECT
 COALESCE((SELECT sum(byte_size) FROM space_message_attachments WHERE space_id=$1 AND lifecycle_state IN ('ready','recovery')),0)
 +COALESCE((SELECT sum(byte_size) FROM space_artifact_versions WHERE space_id=$1),0),
 COALESCE((SELECT sum(requested_byte_size) FROM space_library_uploads WHERE space_id=$1 AND `+uploadUnderWaySQL+`),0)`, spaceID).
		Scan(&space.UsedBytes, &space.ReservedBytes)
	return storageUsageState{Personal: personal, Space: space}, err
}
