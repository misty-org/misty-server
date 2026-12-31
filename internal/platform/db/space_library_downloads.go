package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

func (db *Database) MessageAttachmentDownload(ctx context.Context, userID, spaceID, attachmentID string) (*LibraryDownload, error) {
	out := &LibraryDownload{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return messageAttachmentDownloadTx(ctx, tx, userID, spaceID, attachmentID, out)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrLibraryNotFound
	}
	return out, err
}

func messageAttachmentDownloadTx(ctx context.Context, tx *sql.Tx, userID, spaceID, attachmentID string, out *LibraryDownload) error {
	if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionMessagesRead); err != nil {
		return ErrLibraryForbidden
	}
	var taskTeam string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(t.team_id,'') FROM space_message_attachments a
			LEFT JOIN space_tasks t ON t.id=a.task_id WHERE a.id=$1 AND a.space_id=$2`, attachmentID, spaceID).Scan(&taskTeam); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if taskTeam != "" {
		sees, err := userSeesTeamTx(ctx, tx, userID, taskTeam)
		if err != nil {
			return err
		}
		if !sees {
			return sql.ErrNoRows
		}
	}
	return tx.QueryRowContext(ctx, `SELECT b.r2_object_key,a.display_name,b.server_detected_mime_type,b.byte_size,b.sha256
			FROM space_message_attachments a
			JOIN library_blobs b ON b.id=a.blob_id
			LEFT JOIN space_messages m ON m.id=a.message_id
			WHERE a.id=$1 AND a.space_id=$2 AND a.lifecycle_state='ready' AND b.lifecycle_state='ready'
			  AND ((a.message_id IS NULL AND a.task_id IS NULL AND a.shared_turn_id IS NULL AND a.uploader_user_id=$3) OR a.task_id IS NOT NULL OR a.shared_turn_id IS NOT NULL OR (m.id IS NOT NULL AND `+spaceMessageVisibleTo("$3")+`))`, attachmentID, spaceID, userID).
		Scan(&out.ObjectKey, &out.Filename, &out.MIMEType, &out.ByteSize, &out.SHA256)
}

func loadCompletedLibraryUploadTx(ctx context.Context, tx *sql.Tx, upload *LibraryUpload, result *CompleteLibraryUploadResult) error {
	attachment := &MessageAttachment{}
	if err := scanMessageAttachment(tx.QueryRowContext(ctx, messageAttachmentSelect+` WHERE a.upload_id=$1`, upload.ID), attachment); err != nil {
		return err
	}
	result.Attachment, result.File = attachment, attachedFile(attachment)
	return nil
}

// attachedFile is what an upload answers about the file it became.
func attachedFile(a *MessageAttachment) LibraryFile {
	return LibraryFile{ID: a.FileID, BlobID: a.FileID, UploaderUserID: a.UploaderUserID, OriginalFilename: a.DisplayName,
		IntrinsicMetadata: json.RawMessage(`{}`), LifecycleState: a.LifecycleState, OriginalUploadedAt: a.CreatedAt, Version: 1}
}

func scanLibraryUpload(scanner interface{ Scan(...any) error }, out *LibraryUpload) error {
	return scanner.Scan(&out.ID, &out.SpaceID, &out.UserID, &out.ObjectKey, &out.OriginalFilename, &out.Purpose, &out.ClientDeclaredMIMEType, &out.RequestedByteSize, &out.ClientSHA256, &out.VerifiedByteSize, &out.VerifiedSHA256, &out.DetectedMIMEType, &out.State, &out.FileID, &out.UploadTokenHash, &out.ErrorCode, &out.ExpiresAt, &out.Version, &out.CreatedAt, &out.UpdatedAt)
}

const messageAttachmentSelect = `SELECT a.id,a.space_id,COALESCE(a.message_id,''),a.blob_id,a.upload_id,a.uploader_user_id,
    a.display_name,a.alt_text,a.spoiler,a.duration_ms,a.waveform,a.transcript,a.lifecycle_state,a.created_at,a.deleted_at,a.recover_until,
    COALESCE(b.server_detected_mime_type,''),COALESCE(b.byte_size,0)
    FROM space_message_attachments a
    LEFT JOIN library_blobs b ON b.id=a.blob_id AND a.lifecycle_state='ready' AND b.lifecycle_state='ready'`

func scanMessageAttachment(scanner interface{ Scan(...any) error }, out *MessageAttachment) error {
	var durationMs sql.NullInt64
	var rawWaveform []byte
	if err := scanner.Scan(&out.ID, &out.SpaceID, &out.MessageID, &out.FileID, &out.UploadID, &out.UploaderUserID, &out.DisplayName, &out.AltText, &out.Spoiler, &durationMs, &rawWaveform, &out.Transcript, &out.LifecycleState, &out.CreatedAt, &out.DeletedAt, &out.RecoverUntil, &out.MIMEType, &out.SizeBytes); err != nil {
		return err
	}
	if durationMs.Valid {
		v := int(durationMs.Int64)
		out.DurationMs = &v
	} else {
		out.DurationMs = nil
	}
	if len(rawWaveform) > 0 {
		var bars []int
		if json.Unmarshal(rawWaveform, &bars) == nil && len(bars) > 0 {
			out.Waveform = bars
		}
	} else {
		out.Waveform = nil
	}
	return nil
}
