package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

func (db *Database) CompleteLibraryUpload(ctx context.Context, userID, spaceID, uploadID, tokenHash string, verifiedSize int64, verifiedSHA, detectedMIME string) (*CompleteLibraryUploadResult, error) {
	result := &CompleteLibraryUploadResult{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		upload := &result.Upload
		if err := scanLibraryUpload(tx.QueryRowContext(ctx, `SELECT id,space_id,user_id,object_key,original_filename,purpose,client_declared_mime_type,requested_byte_size,client_sha256,verified_byte_size,COALESCE(verified_sha256,''),COALESCE(detected_mime_type,''),state,COALESCE(blob_id,''),upload_token_hash,COALESCE(error_code,''),expires_at,version,created_at,updated_at FROM space_library_uploads WHERE id=$1 AND space_id=$2 AND user_id=$3 FOR UPDATE`, uploadID, spaceID, userID), upload); err != nil {
			return err
		}
		if upload.UploadTokenHash != tokenHash || upload.ExpiresAt.Before(time.Now()) {
			return ErrLibraryForbidden
		}
		if upload.Purpose != UploadPurposeChatAttachment {
			return ErrLibraryInvalid
		}
		if upload.State == "ready" {
			return loadCompletedLibraryUploadTx(ctx, tx, upload, result)
		}
		if upload.State != "uploaded_unverified" && upload.State != "quarantined" && upload.State != "scanning" && upload.State != "processing" {
			return ErrLibraryConflict
		}
		if verifiedSize != upload.RequestedByteSize || verifiedSHA != upload.ClientSHA256 || verifiedSize < 1 || detectedMIME == "" {
			return ErrLibraryUploadMismatch
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "library:blob:"+spaceID+":"+verifiedSHA+fmt.Sprint(verifiedSize)); err != nil {
			return err
		}
		blobID, objectKey, blobMIME := "", upload.ObjectKey, detectedMIME
		err := tx.QueryRowContext(ctx, `SELECT id,r2_object_key,COALESCE(server_detected_mime_type,'') FROM library_blobs WHERE space_id=$1 AND sha256=$2 AND byte_size=$3 AND lifecycle_state='ready' LIMIT 1`, spaceID, verifiedSHA, verifiedSize).Scan(&blobID, &objectKey, &blobMIME)
		if errors.Is(err, sql.ErrNoRows) {
			blobID = "blob_" + uuid.NewString()
			if _, err = tx.ExecContext(ctx, `INSERT INTO library_blobs(id,space_id,r2_object_key,sha256,byte_size,client_declared_mime_type,server_detected_mime_type,scan_status,processing_status,lifecycle_state) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'ready','ready')`, blobID, spaceID, upload.ObjectKey, verifiedSHA, verifiedSize, upload.ClientDeclaredMIMEType, detectedMIME, "clean"); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if objectKey != upload.ObjectKey {
			result.DiscardObjectKey = upload.ObjectKey
		}
		spoiler := strings.HasPrefix(upload.OriginalFilename, "SPOILER_")
		attachment := &MessageAttachment{MIMEType: blobMIME, SizeBytes: verifiedSize, ID: "attachment_" + uuid.NewString(), SpaceID: spaceID, FileID: blobID, UploadID: upload.ID, UploaderUserID: userID, DisplayName: upload.OriginalFilename, Spoiler: spoiler, LifecycleState: "ready"}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_message_attachments(id,space_id,blob_id,upload_id,uploader_user_id,display_name,byte_size,spoiler) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at`, attachment.ID, spaceID, blobID, upload.ID, userID, upload.OriginalFilename, verifiedSize, spoiler).Scan(&attachment.CreatedAt); err != nil {
			return err
		}
		result.Attachment, result.File = attachment, attachedFile(attachment)
		if err := tx.QueryRowContext(ctx, `UPDATE space_library_uploads SET verified_byte_size=$1,verified_sha256=$2,detected_mime_type=$3,state='ready',blob_id=$4,finalized_at=NOW(),version=version+1,updated_at=NOW() WHERE id=$5 RETURNING version,updated_at`, verifiedSize, verifiedSHA, detectedMIME, blobID, upload.ID).Scan(&upload.Version, &upload.UpdatedAt); err != nil {
			return err
		}
		upload.VerifiedByteSize, upload.VerifiedSHA256, upload.DetectedMIMEType, upload.State, upload.FileID = &verifiedSize, verifiedSHA, detectedMIME, "ready", blobID
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "library.upload.ready", upload.ID, map[string]any{"upload_id": upload.ID, "state": "ready", "item_id": attachment.ID, "purpose": upload.Purpose}); err != nil {
			return err
		}
		return nil
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrLibraryNotFound
	}
	return result, err
}
