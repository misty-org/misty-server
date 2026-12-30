package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func retireLibraryBlobsIfUnusedTx(ctx context.Context, tx *sql.Tx, blobIDs []string) ([]string, error) {
	keys := []string{}
	seen := map[string]bool{}
	for _, blobID := range blobIDs {
		if seen[blobID] {
			continue
		}
		seen[blobID] = true
		var spaceID, sha, state string
		var byteSize int64
		err := tx.QueryRowContext(ctx, `SELECT space_id,sha256,byte_size,lifecycle_state FROM library_blobs WHERE id=$1`, blobID).Scan(&spaceID, &sha, &byteSize, &state)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if state != "ready" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "library:blob:"+spaceID+":"+sha+fmt.Sprint(byteSize)); err != nil {
			return nil, err
		}
		// Whoever is about to use the same content holds it for reading; the question below is asked once they are done.
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM library_blobs WHERE id=$1 FOR UPDATE`, blobID); err != nil {
			return nil, err
		}
		var key string
		err = tx.QueryRowContext(ctx, `UPDATE library_blobs b SET lifecycle_state='deleted',deleted_at=NOW(),version=version+1,updated_at=NOW()
			WHERE b.id=$1 AND b.lifecycle_state='ready'
			AND NOT EXISTS(SELECT 1 FROM space_message_attachments a WHERE a.blob_id=b.id AND a.lifecycle_state IN ('ready','recovery'))
			AND NOT EXISTS(SELECT 1 FROM space_artifact_versions av WHERE av.blob_key=b.r2_object_key)
			AND NOT EXISTS(SELECT 1 FROM space_report_files rf WHERE rf.blob_id=b.id)
			RETURNING b.r2_object_key`, blobID).Scan(&key)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET state='deleted',version=version+1,updated_at=NOW() WHERE object_key=$1 AND state='ready'`, key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}
