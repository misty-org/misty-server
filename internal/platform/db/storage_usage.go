package db

import (
	"context"
	"database/sql"
)

type storageUsageState struct {
	Personal StorageUsageDimension
	Space    StorageUsageDimension
}

func lockAccountStorageTx(ctx context.Context, tx *sql.Tx, user string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "storage-personal:"+user)
	return err
}

func accountStorageTx(ctx context.Context, tx *sql.Tx, user string) (StorageUsageDimension, error) {
	var previous sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT current_setting('app.rls_mode',true)`).Scan(&previous); err != nil {
		return StorageUsageDimension{}, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.rls_mode','service',true)`); err != nil {
		return StorageUsageDimension{}, err
	}
	defer tx.ExecContext(ctx, `SELECT set_config('app.rls_mode',$1,true)`, previous.String)
	var objects, reserved, database int64
	err := tx.QueryRowContext(ctx, `WITH boosted AS (
 SELECT b.space_id FROM space_boosts b JOIN space_members m ON m.space_id=b.space_id AND m.user_id=b.user_id
 GROUP BY b.space_id HAVING sum(b.boosts)>=$2)
 SELECT
 COALESCE((SELECT sum(octet_length(body)) FROM global_messages WHERE sender_user_id=$1),0)+
 COALESCE((SELECT sum(a.byte_size) FROM global_attachments a JOIN global_messages m ON m.id=a.message_id WHERE m.sender_user_id=$1),0)+
 COALESCE((SELECT sum(octet_length(p.instructions)) FROM agent_publications p JOIN personal_agent_identities a ON a.id=p.source_id WHERE a.owner_id=$1),0)+
 COALESCE((SELECT sum(octet_length(instructions)) FROM personal_agent_identities WHERE owner_id=$1),0)+
 COALESCE((SELECT sum(octet_length(m.body)) FROM space_agent_messages m JOIN space_agent_threads t ON t.id=m.thread_id WHERE t.maker_user_id=$1 AND t.personal_agent_id IS NOT NULL),0)+
 COALESCE((SELECT sum(octet_length(q.body)) FROM space_agent_queue q JOIN space_agent_threads t ON t.id=q.thread_id WHERE t.maker_user_id=$1 AND t.personal_agent_id IS NOT NULL),0)+
 COALESCE((SELECT sum(COALESCE(octet_length(session_state),0)+COALESCE(octet_length(title),0)) FROM space_agent_threads WHERE maker_user_id=$1 AND personal_agent_id IS NOT NULL),0)+
 COALESCE((SELECT sum(byte_size) FROM personal_artifact_versions WHERE owner_id=$1),0)+
 COALESCE((SELECT sum(logical_bytes) FROM space_storage_contributions WHERE user_id=$1 AND state IN ('active','recovery') AND space_id NOT IN (SELECT space_id FROM boosted)),0),
 COALESCE((SELECT sum(reserved_bytes) FROM space_upload_reservations WHERE user_id=$1 AND state='active' AND space_id NOT IN (SELECT space_id FROM boosted)),0),
 COALESCE((SELECT sum(octet_length(content::text)) FROM space_messages WHERE sender_user_id=$1 AND space_id NOT IN (SELECT space_id FROM boosted)),0)+
 COALESCE((SELECT sum(octet_length(title_projection)+octet_length(markdown_projection)+octet_length(plain_text_projection)+octet_length(shared_tags::text)) FROM space_notes WHERE creator_user_id=$1 AND space_id NOT IN (SELECT space_id FROM boosted)),0)`, user, boostedSpacesThreshold()).Scan(&objects, &reserved, &database)
	return StorageUsageDimension{UsedBytes: objects + database, ReservedBytes: reserved}, err
}

func storageUsageStateTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, lock bool) (storageUsageState, error) {
	if lock {
		if err := lockAccountStorageTx(ctx, tx, userID); err != nil {
			return storageUsageState{}, err
		}
	}
	personal, err := accountStorageTx(ctx, tx, userID)
	if err != nil {
		return storageUsageState{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO space_storage_usage(space_id) VALUES($1) ON CONFLICT DO NOTHING`, spaceID); err != nil {
		return storageUsageState{}, err
	}
	var space StorageUsageDimension
	if err = tx.QueryRowContext(ctx, `SELECT used_bytes,reserved_bytes FROM space_storage_usage WHERE space_id=$1`, spaceID).Scan(&space.UsedBytes, &space.ReservedBytes); err != nil {
		return storageUsageState{}, err
	}
	return storageUsageState{Personal: personal, Space: space}, nil
}

func prepareStorageReservationTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) error {
	if err := lockAccountStorageTx(ctx, tx, userID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO space_storage_usage(space_id) VALUES($1) ON CONFLICT DO NOTHING`, spaceID)
	return err
}
