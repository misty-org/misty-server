package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

const (
	ArtifactBlobMIME = "application/octet-stream"
	MaxArtifactBytes = int64(5_000_000_000_000)
)

type ArtifactUpload struct {
	ID                string
	SpaceID           string
	ObjectKey         string
	SHA256            string
	Size              int64
	State             string
	MultipartUploadID string
	PartSize          int64
	ExpiresAt         time.Time
}

func (u ArtifactUpload) Pending() bool {
	return u.State == "initiated" || u.State == "uploading" || u.State == "uploaded_unverified"
}

type ArtifactUploadStart struct {
	Upload   ArtifactUpload
	Present  bool
	Released []ArtifactUpload
}

const artifactUploadSelect = `SELECT id,space_id,object_key,client_sha256,requested_byte_size,state,
	COALESCE(multipart_upload_id,''),COALESCE(multipart_part_size,0),expires_at FROM space_library_uploads`

func scanArtifactUpload(row interface{ Scan(...any) error }) (ArtifactUpload, error) {
	var upload ArtifactUpload
	err := row.Scan(&upload.ID, &upload.SpaceID, &upload.ObjectKey, &upload.SHA256, &upload.Size, &upload.State,
		&upload.MultipartUploadID, &upload.PartSize, &upload.ExpiresAt)
	return upload, err
}

func spaceSecurityDomainTx(ctx context.Context, tx *sql.Tx, spaceID string) (string, error) {
	var domainID string
	err := tx.QueryRowContext(ctx, `SELECT security_domain_id FROM spaces WHERE id=$1 FOR SHARE`, spaceID).Scan(&domainID)
	return domainID, err
}

func artifactBlobKeyTx(ctx context.Context, tx *sql.Tx, domainID, sha string, size int64) (string, error) {
	var key string
	err := tx.QueryRowContext(ctx, `SELECT r2_object_key FROM library_blobs
		WHERE security_domain_id=$1 AND sha256=$2 AND byte_size=$3 AND lifecycle_state='ready' FOR SHARE`, domainID, sha, size).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return key, err
}

func NewArtifactObjectKey() string { return "library/" + strings.ReplaceAll(uuid.NewString(), "-", "") }

func artifactUploadTokenHash() string {
	sum := sha256.Sum256([]byte("artifact:" + uuid.NewString()))
	return hex.EncodeToString(sum[:])
}

func validArtifactContent(sha string, size int64) bool {
	return sha256Hex(sha) && size >= 1 && size <= MaxArtifactBytes
}

func sha256Hex(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func requireArtifactWriteTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) error {
	return requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionArtifactsWrite)
}

func (db *Database) StartArtifactUpload(ctx context.Context, userID, spaceID, sha string, size int64, expiresAt time.Time) (*ArtifactUploadStart, error) {
	if !validArtifactContent(sha, size) || !expiresAt.After(time.Now()) {
		return nil, ErrLibraryInvalid
	}
	out := &ArtifactUploadStart{Released: []ArtifactUpload{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		if err := requireSpaceUploadSizeTx(ctx, tx, userID, spaceID, size); err != nil {
			return err
		}
		domainID, err := spaceSecurityDomainTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		if err := prepareStorageReservationTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, artifactUploadSelect+` WHERE purpose='artifact' AND space_id=$1 AND user_id=$2
			AND client_sha256=$3 AND requested_byte_size=$4 AND state IN ('initiated','uploading','uploaded_unverified','ready')
			ORDER BY created_at DESC,id FOR UPDATE`, spaceID, userID, sha, size)
		if err != nil {
			return err
		}
		var ready *ArtifactUpload
		pending := []ArtifactUpload{}
		for rows.Next() {
			upload, err := scanArtifactUpload(rows)
			if err != nil {
				rows.Close()
				return err
			}
			if upload.State == "ready" {
				if ready == nil {
					ready = &upload
				}
				continue
			}
			pending = append(pending, upload)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		key, err := artifactBlobKeyTx(ctx, tx, domainID, sha, size)
		if err != nil {
			return err
		}
		if key != "" {
			out.Present, out.Released = true, pending
			if err := releaseArtifactUploadsTx(ctx, tx, spaceID, pending, "superseded"); err != nil {
				return err
			}
			if ready != nil {
				out.Upload = *ready
				return nil
			}
			out.Upload = ArtifactUpload{ID: "upload_" + uuid.NewString(), SpaceID: spaceID, ObjectKey: NewArtifactObjectKey(),
				SHA256: sha, Size: size, State: "ready", ExpiresAt: time.Now().UTC()}
			_, err := tx.ExecContext(ctx, `INSERT INTO space_library_uploads(id,space_id,security_domain_id,user_id,object_key,original_filename,purpose,
				client_declared_mime_type,requested_byte_size,client_sha256,verified_byte_size,verified_sha256,detected_mime_type,state,upload_token_hash,expires_at,finalized_at)
				VALUES($1,$2,$3,$4,$5,$6,'artifact',$7,$8,$6,$8,$6,$7,'ready',$9,$10,NOW())`,
				out.Upload.ID, spaceID, domainID, userID, out.Upload.ObjectKey, sha, ArtifactBlobMIME, size, artifactUploadTokenHash(), out.Upload.ExpiresAt)
			return err
		}
		if len(pending) > 0 {
			out.Upload, out.Released = pending[0], pending[1:]
			if err := releaseArtifactUploadsTx(ctx, tx, spaceID, out.Released, "superseded"); err != nil {
				return err
			}
			out.Upload.ExpiresAt = expiresAt
			if _, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET expires_at=$2,version=version+1,updated_at=NOW() WHERE id=$1`, out.Upload.ID, expiresAt); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE space_upload_reservations SET expires_at=$2,updated_at=NOW() WHERE upload_id=$1 AND state='active'`, out.Upload.ID, expiresAt)
			return err
		}
		if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, size); err != nil {
			return err
		}
		out.Upload = ArtifactUpload{ID: "upload_" + uuid.NewString(), SpaceID: spaceID, ObjectKey: NewArtifactObjectKey(),
			SHA256: sha, Size: size, State: "initiated", ExpiresAt: expiresAt}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_library_uploads(id,space_id,security_domain_id,user_id,object_key,original_filename,purpose,
			client_declared_mime_type,requested_byte_size,client_sha256,state,upload_token_hash,expires_at)
			VALUES($1,$2,$3,$4,$5,$6,'artifact',$7,$8,$6,'initiated',$9,$10)`,
			out.Upload.ID, spaceID, domainID, userID, out.Upload.ObjectKey, sha, ArtifactBlobMIME, size, artifactUploadTokenHash(), expiresAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_upload_reservations(upload_id,space_id,user_id,reserved_bytes,state,expires_at)
			VALUES($1,$2,$3,$4,'active',$5)`, out.Upload.ID, spaceID, userID, size, expiresAt); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_storage_usage SET reserved_bytes=reserved_bytes+$1,version=version+1,updated_at=NOW() WHERE space_id=$2`, size, spaceID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func releaseArtifactUploadsTx(ctx context.Context, tx *sql.Tx, spaceID string, uploads []ArtifactUpload, code string) error {
	if len(uploads) == 0 {
		return nil
	}
	ids := make([]string, len(uploads))
	for i, upload := range uploads {
		ids[i] = upload.ID
	}
	var released int64
	if err := tx.QueryRowContext(ctx, `WITH released AS (
		UPDATE space_upload_reservations SET state='released',updated_at=NOW() WHERE upload_id=ANY($1) AND state='active' RETURNING reserved_bytes)
		SELECT COALESCE(sum(reserved_bytes),0) FROM released`, pq.Array(ids)).Scan(&released); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_storage_usage SET reserved_bytes=GREATEST(0,reserved_bytes-$1),version=version+1,updated_at=NOW() WHERE space_id=$2`, released, spaceID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET state='rejected',error_code=$2,version=version+1,updated_at=NOW() WHERE id=ANY($1)`, pq.Array(ids), code)
	return err
}

func (db *Database) ArtifactUploadByID(ctx context.Context, userID, spaceID, uploadID string) (*ArtifactUpload, error) {
	var upload ArtifactUpload
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		var err error
		upload, err = scanArtifactUpload(tx.QueryRowContext(ctx, artifactUploadSelect+` WHERE id=$1 AND space_id=$2 AND user_id=$3 AND purpose='artifact'`, uploadID, spaceID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLibraryNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &upload, nil
}

func (db *Database) SetArtifactUploadMultipart(ctx context.Context, userID, spaceID, uploadID, multipartID string, partSize int64) error {
	if multipartID == "" || partSize < 1 {
		return ErrLibraryInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET multipart_upload_id=$4,multipart_part_size=$5,version=version+1,updated_at=NOW()
			WHERE id=$1 AND space_id=$2 AND user_id=$3 AND purpose='artifact' AND multipart_upload_id IS NULL AND state='initiated'`,
			uploadID, spaceID, userID, multipartID, partSize)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return ErrLibraryConflict
		}
		return nil
	})
}

func (db *Database) MarkArtifactUploadLanded(ctx context.Context, userID, spaceID, uploadID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET state='uploaded_unverified',verified_byte_size=requested_byte_size,
			verified_sha256=client_sha256,detected_mime_type=client_declared_mime_type,version=version+1,updated_at=NOW()
			WHERE id=$1 AND space_id=$2 AND user_id=$3 AND purpose='artifact' AND state IN ('initiated','uploading')`, uploadID, spaceID, userID)
		return err
	})
}

func (db *Database) RejectArtifactUpload(ctx context.Context, userID, spaceID, uploadID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		upload, err := scanArtifactUpload(tx.QueryRowContext(ctx, artifactUploadSelect+` WHERE id=$1 AND space_id=$2 AND user_id=$3 AND purpose='artifact' FOR UPDATE`, uploadID, spaceID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLibraryNotFound
		}
		if err != nil || !upload.Pending() {
			return err
		}
		if err := releaseArtifactUploadsTx(ctx, tx, spaceID, []ArtifactUpload{upload}, "object_missing_or_mismatched"); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_library_uploads SET state='invalid' WHERE id=$1`, uploadID)
		return err
	})
}

func finishArtifactUploadTx(ctx context.Context, tx *sql.Tx, spaceID, domainID string, upload ArtifactUpload) (int64, string, error) {
	var created string
	err := tx.QueryRowContext(ctx, `INSERT INTO library_blobs(id,security_domain_id,r2_object_key,sha256,byte_size,client_declared_mime_type,server_detected_mime_type,scan_status,processing_status,lifecycle_state)
		VALUES($1,$2,$3,$4,$5,$6,$6,'skipped','ready','ready')
		ON CONFLICT (security_domain_id,sha256,byte_size) WHERE lifecycle_state<>'deleted' DO NOTHING
		RETURNING r2_object_key`, "blob_"+uuid.NewString(), domainID, upload.ObjectKey, upload.SHA256, upload.Size, ArtifactBlobMIME).Scan(&created)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, "", err
	}
	discard, state := "", "ready"
	if created == "" {
		discard, state = upload.ObjectKey, "deleted"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_library_uploads SET state=$2,finalized_at=NOW(),version=version+1,updated_at=NOW() WHERE id=$1`, upload.ID, state); err != nil {
		return 0, "", err
	}
	var held int64
	err = tx.QueryRowContext(ctx, `UPDATE space_upload_reservations SET state='consumed',updated_at=NOW() WHERE upload_id=$1 AND state='active' RETURNING reserved_bytes`, upload.ID).Scan(&held)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, "", err
	}
	if held > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE space_storage_usage SET reserved_bytes=GREATEST(0,reserved_bytes-$1),version=version+1,updated_at=NOW() WHERE space_id=$2`, held, spaceID); err != nil {
			return 0, "", err
		}
	}
	return held, discard, nil
}

type artifactBlob struct {
	key  string
	sha  string
	size int64
}

func resolveArtifactUploadTx(ctx context.Context, tx *sql.Tx, userID, spaceID, uploadID string) (artifactBlob, int64, []string, error) {
	upload, err := scanArtifactUpload(tx.QueryRowContext(ctx, artifactUploadSelect+` WHERE id=$1 AND space_id=$2 AND user_id=$3 AND purpose='artifact' FOR UPDATE`, uploadID, spaceID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return artifactBlob{}, 0, nil, ErrLibraryInvalid
	}
	if err != nil {
		return artifactBlob{}, 0, nil, err
	}
	if !validArtifactContent(upload.SHA256, upload.Size) {
		return artifactBlob{}, 0, nil, ErrLibraryInvalid
	}
	if err := requireSpaceUploadSizeTx(ctx, tx, userID, spaceID, upload.Size); err != nil {
		return artifactBlob{}, 0, nil, err
	}
	if err := prepareStorageReservationTx(ctx, tx, userID, spaceID); err != nil {
		return artifactBlob{}, 0, nil, err
	}
	domainID, err := spaceSecurityDomainTx(ctx, tx, spaceID)
	if err != nil {
		return artifactBlob{}, 0, nil, err
	}
	var held int64
	discard := []string{}
	switch upload.State {
	case "ready", "deleted":
	case "uploaded_unverified":
		var key string
		if held, key, err = finishArtifactUploadTx(ctx, tx, spaceID, domainID, upload); err != nil {
			return artifactBlob{}, 0, nil, err
		}
		if key != "" {
			discard = append(discard, key)
		}
	default:
		return artifactBlob{}, 0, nil, ErrArtifactUploadIncomplete
	}
	key, err := artifactBlobKeyTx(ctx, tx, domainID, upload.SHA256, upload.Size)
	if err != nil {
		return artifactBlob{}, 0, nil, err
	}
	if key == "" {
		return artifactBlob{}, 0, nil, ErrArtifactBlobMissing
	}
	return artifactBlob{key: key, sha: upload.SHA256, size: upload.Size}, held, discard, nil
}

func (db *Database) EnsureArtifactBlob(ctx context.Context, spaceID, objectKey, sha string, size int64) (string, error) {
	if !validArtifactContent(sha, size) {
		return "", ErrLibraryInvalid
	}
	var key string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		domainID, err := spaceSecurityDomainTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO library_blobs(id,security_domain_id,r2_object_key,sha256,byte_size,client_declared_mime_type,server_detected_mime_type,scan_status,processing_status,lifecycle_state)
			VALUES($1,$2,$3,$4,$5,$6,$6,'skipped','ready','ready')
			ON CONFLICT (security_domain_id,sha256,byte_size) WHERE lifecycle_state<>'deleted' DO NOTHING
			RETURNING r2_object_key`, "blob_"+uuid.NewString(), domainID, objectKey, sha, size, ArtifactBlobMIME).Scan(&key)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		key, err = artifactBlobKeyTx(ctx, tx, domainID, sha, size)
		return err
	})
	if err != nil {
		return "", err
	}
	return key, nil
}

func (db *Database) RetireArtifactBlobs(ctx context.Context, keys []string) ([]string, error) {
	const batchSize = 32
	retired := []string{}
	for start := 0; start < len(keys); start += batchSize {
		batch := keys[start:min(start+batchSize, len(keys))]
		var gone []string
		err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT id FROM library_blobs WHERE r2_object_key=ANY($1) ORDER BY id`, pq.Array(batch))
			if err != nil {
				return err
			}
			ids := []string{}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return err
				}
				ids = append(ids, id)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			gone, err = retireLibraryBlobsIfUnusedTx(ctx, tx, ids)
			return err
		})
		if err != nil {
			return retired, err
		}
		retired = append(retired, gone...)
	}
	return retired, nil
}
