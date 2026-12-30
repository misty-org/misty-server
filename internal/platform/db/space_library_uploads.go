package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

func hasSpacePermissionTx(ctx context.Context, tx *sql.Tx, userID, spaceID, permission string) (bool, error) {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return false, err
	}
	return access.base.Has(permission), nil
}

func requireSpacePermissionTx(ctx context.Context, tx *sql.Tx, userID, spaceID, permission string) error {
	allowed, err := hasSpacePermissionTx(ctx, tx, userID, spaceID, permission)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrLibraryForbidden
	}
	return nil
}

func (db *Database) SpaceStorageUsage(ctx context.Context, userID, spaceID string) (*SpaceStorageUsage, error) {
	out := &SpaceStorageUsage{SpaceID: spaceID, Version: 1}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionStorageViewOwn); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM spaces WHERE id=$1`, spaceID).Scan(&out.OwnerUserID); err != nil {
			return err
		}
		usage, err := storageUsageStateTx(ctx, tx, userID, spaceID)
		if err != nil {
			return err
		}
		out.Personal, out.Space = usage.Personal, usage.Space
		out.PersonalUsedBytes, out.PersonalReservedBytes = usage.Personal.UsedBytes, usage.Personal.ReservedBytes
		out.SpaceUsedBytes, out.SpaceReservedBytes = usage.Space.UsedBytes, usage.Space.ReservedBytes
		out.UsedBytes, out.ReservedBytes = usage.Personal.UsedBytes, usage.Personal.ReservedBytes
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) CreateLibraryUpload(ctx context.Context, userID, spaceID, purpose, filename, declaredMIME string, byteSize int64, clientSHA, objectKey, tokenHash string, expiresAt time.Time) (*LibraryUpload, error) {
	return db.CreateLibraryUploadForConversation(ctx, userID, spaceID, "", purpose, filename, declaredMIME, byteSize, clientSHA, objectKey, tokenHash, expiresAt)
}

func (db *Database) CreateLibraryUploadForConversation(ctx context.Context, userID, spaceID, conversationID, purpose, filename, declaredMIME string, byteSize int64, clientSHA, objectKey, tokenHash string, expiresAt time.Time) (*LibraryUpload, error) {
	return db.createLibraryUpload(ctx, userID, spaceID, conversationID, purpose, filename, declaredMIME, byteSize, clientSHA, objectKey, tokenHash, expiresAt)
}

func uploadObjectSizeAllowed(purpose string, byteSize int64) bool {
	return byteSize >= 1 && byteSize <= MaxUploadBytesForPurpose(purpose) && byteSize <= MaxSpaceStorageBytes
}

func (db *Database) createLibraryUpload(ctx context.Context, userID, spaceID, conversationID, purpose, filename, declaredMIME string, byteSize int64, clientSHA, objectKey, tokenHash string, expiresAt time.Time) (*LibraryUpload, error) {
	permission, purposeKnown := UploadPurposePermission(purpose)
	if !purposeKnown || !uploadObjectSizeAllowed(purpose, byteSize) || len(clientSHA) != 64 || filename == "" || objectKey == "" || tokenHash == "" {
		return nil, ErrLibraryInvalid
	}
	out := &LibraryUpload{ID: "upload_" + uuid.NewString(), SpaceID: spaceID, UserID: userID, ObjectKey: objectKey, OriginalFilename: filename, Purpose: purpose, ClientDeclaredMIMEType: declaredMIME, RequestedByteSize: byteSize, ClientSHA256: clientSHA, State: "initiated", UploadTokenHash: tokenHash, ExpiresAt: expiresAt, Version: 1}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceUploadAccessTx(ctx, tx, userID, spaceID, conversationID, purpose, permission); err != nil {
			return err
		}
		if err := lockAccountStorageTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := RequireAccountStorageRoomTx(ctx, tx, userID, byteSize); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_library_uploads(id,space_id,user_id,object_key,original_filename,purpose,client_declared_mime_type,requested_byte_size,client_sha256,state,upload_token_hash,expires_at,conversation_id)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'initiated',$10,$11,NULLIF($12,'')) RETURNING created_at,updated_at`, out.ID, spaceID, userID, objectKey, filename, purpose, declaredMIME, byteSize, clientSHA, tokenHash, expiresAt, conversationID).Scan(&out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		return nil
	})
	return out, err
}

func requireSpaceUploadAccessTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID, purpose, permission string) error {
	if purpose == UploadPurposeChatAttachment && conversationID != "" {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		return requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, permission)
	}
	if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, permission); err != nil {
		return err
	}
	if purpose == UploadPurposeChatAttachment {
		return requireSpaceMessageWriteTx(ctx, tx, userID, spaceID)
	}
	return nil
}

func (db *Database) LibraryUpload(ctx context.Context, userID, spaceID, uploadID string) (*LibraryUpload, error) {
	out := &LibraryUpload{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return ErrLibraryForbidden
		}
		return scanLibraryUpload(tx.QueryRowContext(ctx, `SELECT id,space_id,user_id,object_key,original_filename,purpose,client_declared_mime_type,requested_byte_size,client_sha256,verified_byte_size,COALESCE(verified_sha256,''),COALESCE(detected_mime_type,''),state,COALESCE(blob_id,''),upload_token_hash,COALESCE(error_code,''),expires_at,version,created_at,updated_at FROM space_library_uploads WHERE id=$1 AND space_id=$2 AND user_id=$3`, uploadID, spaceID, userID), out)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrLibraryNotFound
	}
	return out, err
}

func (db *Database) LibraryUploadDeduplicationObjectKey(ctx context.Context, userID, spaceID, uploadID string) (string, error) {
	var objectKey string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return ErrLibraryForbidden
		}
		err := tx.QueryRowContext(ctx, `SELECT b.r2_object_key
			FROM space_library_uploads u
			JOIN library_blobs b ON b.space_id=u.space_id AND b.sha256=u.client_sha256 AND b.byte_size=u.requested_byte_size AND b.lifecycle_state='ready'
			WHERE u.id=$1 AND u.space_id=$2 AND u.user_id=$3 AND u.state='uploaded_unverified' AND b.r2_object_key<>u.object_key
			LIMIT 1`, uploadID, spaceID, userID).Scan(&objectKey)
		if errors.Is(err, sql.ErrNoRows) {
			objectKey = ""
			return nil
		}
		return err
	})
	return objectKey, err
}
