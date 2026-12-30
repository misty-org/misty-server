package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func (db *Database) ReplaceMissingLibraryUploadDeduplicationObject(ctx context.Context, userID, spaceID, uploadID, missingKey string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return ErrLibraryForbidden
		}
		var sha, uploadKey, state string
		var byteSize int64
		if err := tx.QueryRowContext(ctx, `SELECT client_sha256,requested_byte_size,object_key,state
			FROM space_library_uploads WHERE id=$1 AND space_id=$2 AND user_id=$3 FOR UPDATE`, uploadID, spaceID, userID).
			Scan(&sha, &byteSize, &uploadKey, &state); err != nil {
			return err
		}
		if state != "uploaded_unverified" || missingKey == "" || uploadKey == missingKey {
			return ErrLibraryConflict
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "library:blob:"+spaceID+":"+sha+fmt.Sprint(byteSize)); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE library_blobs
			SET r2_object_key=$1,version=version+1,updated_at=NOW()
			WHERE space_id=$2 AND sha256=$3 AND byte_size=$4 AND lifecycle_state='ready' AND r2_object_key=$5`,
			uploadKey, spaceID, sha, byteSize, missingKey)
		if err != nil {
			return err
		}
		if count, _ := result.RowsAffected(); count == 1 {
			return nil
		}
		var currentKey string
		if err := tx.QueryRowContext(ctx, `SELECT r2_object_key FROM library_blobs WHERE space_id=$1 AND sha256=$2 AND byte_size=$3 AND lifecycle_state='ready' LIMIT 1`, spaceID, sha, byteSize).Scan(&currentKey); err != nil {
			return err
		}
		if currentKey == uploadKey {
			return nil
		}
		return ErrLibraryConflict
	})
}

func (db *Database) SetLibraryUploadState(ctx context.Context, userID, spaceID, uploadID, tokenHash, from, to string) (*LibraryUpload, error) {
	out := &LibraryUpload{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return scanLibraryUpload(tx.QueryRowContext(ctx, `UPDATE space_library_uploads SET state=$1,version=version+1,updated_at=NOW()
			WHERE id=$2 AND space_id=$3 AND user_id=$4 AND upload_token_hash=$5 AND state=$6 AND expires_at>NOW()
			RETURNING id,space_id,user_id,object_key,original_filename,purpose,client_declared_mime_type,requested_byte_size,client_sha256,verified_byte_size,COALESCE(verified_sha256,''),COALESCE(detected_mime_type,''),state,COALESCE(blob_id,''),upload_token_hash,COALESCE(error_code,''),expires_at,version,created_at,updated_at`, to, uploadID, spaceID, userID, tokenHash, from), out)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrLibraryConflict
	}
	return out, err
}

func (db *Database) RejectLibraryUpload(ctx context.Context, userID, spaceID, uploadID, tokenHash, state, errorCode string) error {
	if state != "rejected" && state != "infected" && state != "invalid" && state != "processing_failed" && state != "expired" {
		return ErrLibraryInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var upload LibraryUpload
		if err := scanLibraryUpload(tx.QueryRowContext(ctx, `SELECT id,space_id,user_id,object_key,original_filename,purpose,client_declared_mime_type,requested_byte_size,client_sha256,verified_byte_size,COALESCE(verified_sha256,''),COALESCE(detected_mime_type,''),state,COALESCE(blob_id,''),upload_token_hash,COALESCE(error_code,''),expires_at,version,created_at,updated_at FROM space_library_uploads WHERE id=$1 AND space_id=$2 AND user_id=$3 FOR UPDATE`, uploadID, spaceID, userID), &upload); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrLibraryNotFound
			}
			return err
		}
		if upload.UploadTokenHash != tokenHash {
			return ErrLibraryForbidden
		}
		if upload.State == "ready" {
			return ErrLibraryConflict
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET state=$1,error_code=$2,version=version+1,updated_at=NOW() WHERE id=$3`, state, errorCode, upload.ID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "library.upload."+state, upload.ID, map[string]any{"upload_id": upload.ID, "state": state, "error_code": errorCode}); err != nil {
			return err
		}
		return nil
	})
}

func (db *Database) ExpireLibraryUploads(ctx context.Context, limit int) ([]ExpiredLibraryUpload, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	out := []ExpiredLibraryUpload{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `UPDATE space_library_uploads SET state='expired',error_code='upload_expired',version=version+1,updated_at=NOW()
			WHERE id IN (SELECT id FROM space_library_uploads WHERE `+uploadUnderWaySQL+` AND expires_at<=NOW()
				ORDER BY expires_at LIMIT $1 FOR UPDATE SKIP LOCKED) RETURNING id,object_key`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item ExpiredLibraryUpload
			if err := rows.Scan(&item.ID, &item.ObjectKey); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}
