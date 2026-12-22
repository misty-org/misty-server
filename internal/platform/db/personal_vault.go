package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type EncryptedPersonalBlob struct {
	ID              string          `json:"id"`
	ServerID        string          `json:"server_id"`
	OwnerUserID     string          `json:"owner_user_id"`
	Kind            string          `json:"kind"`
	ObjectID        string          `json:"object_id"`
	Revision        int64           `json:"revision"`
	AADMetadata     json.RawMessage `json:"aad_metadata"`
	Ciphertext      []byte          `json:"ciphertext"`
	WrappedKeysJSON json.RawMessage `json:"wrapped_keys_json"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
	DeletedAt       *time.Time      `json:"deleted_at,omitempty"`
}

type PutEncryptedBlobInput struct {
	ID               string
	Kind             string
	ObjectID         string
	ExpectedRevision int64
	AADMetadata      json.RawMessage
	Ciphertext       []byte
	WrappedKeysJSON  json.RawMessage
}

type ListEncryptedBlobsFilter struct {
	Kind           string
	ObjectID       string
	IncludeDeleted bool
}

func scanEncryptedBlob(scanner interface{ Scan(...any) error }) (*EncryptedPersonalBlob, error) {
	var (
		b           EncryptedPersonalBlob
		aad         []byte
		wrappedKeys []byte
		deletedAt   sql.NullTime
	)
	if err := scanner.Scan(
		&b.ID, &b.ServerID, &b.OwnerUserID, &b.Kind, &b.ObjectID, &b.Revision,
		&aad, &b.Ciphertext, &wrappedKeys, &b.CreatedAt, &b.UpdatedAt, &deletedAt,
	); err != nil {
		return nil, err
	}
	b.AADMetadata = json.RawMessage(aad)
	b.WrappedKeysJSON = json.RawMessage(wrappedKeys)
	if deletedAt.Valid {
		t := deletedAt.Time
		b.DeletedAt = &t
	}
	return &b, nil
}

func (db *Database) ListEncryptedPersonalBlobs(ctx context.Context, userID, deviceID string, filter ListEncryptedBlobsFilter) ([]EncryptedPersonalBlob, error) {
	if filter.Kind != "" && !validVaultBlobKinds[filter.Kind] {
		return nil, ErrVaultInvalid
	}
	out := []EncryptedPersonalBlob{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, kind, object_id, revision,
			       aad_metadata, ciphertext, wrapped_keys_json, created_at, updated_at, deleted_at
			FROM encrypted_personal_blobs
			WHERE owner_user_id = $1
			  AND server_id = $2
			  AND ($3 = '' OR kind = $3)
			  AND ($4 = '' OR object_id = $4)
			  AND ($5 OR deleted_at IS NULL)
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID, filter.Kind, filter.ObjectID, filter.IncludeDeleted)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			b, err := scanEncryptedBlob(rows)
			if err != nil {
				return err
			}
			out = append(out, *b)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) GetEncryptedPersonalBlob(ctx context.Context, userID, deviceID, blobID string) (*EncryptedPersonalBlob, error) {
	blobID = strings.TrimSpace(blobID)
	if blobID == "" {
		return nil, ErrVaultInvalid
	}
	var out *EncryptedPersonalBlob
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		row := tx.QueryRowContext(ctx, `
			SELECT id, server_id, owner_user_id, kind, object_id, revision,
			       aad_metadata, ciphertext, wrapped_keys_json, created_at, updated_at, deleted_at
			FROM encrypted_personal_blobs
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND deleted_at IS NULL
		`, blobID, userID, serverID)
		b, err := scanEncryptedBlob(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVaultNotFound
		}
		if err != nil {
			return err
		}
		out = b
		return nil
	})
	return out, err
}

func (db *Database) PutEncryptedPersonalBlob(ctx context.Context, userID, deviceID string, in PutEncryptedBlobInput) (*EncryptedPersonalBlob, error) {
	id := strings.TrimSpace(in.ID)
	objID := strings.TrimSpace(in.ObjectID)
	if id == "" || len(id) > 128 || !validVaultBlobKinds[in.Kind] || objID == "" || len(objID) > 256 ||
		in.ExpectedRevision < 0 || len(in.Ciphertext) == 0 || len(in.Ciphertext) > MaxVaultCiphertextBytes {
		return nil, ErrVaultInvalid
	}
	aad, err := compactVaultJSONObject(in.AADMetadata, true)
	if err != nil {
		return nil, err
	}
	wrapped, err := compactVaultJSONObject(in.WrappedKeysJSON, false)
	if err != nil {
		return nil, err
	}
	var out *EncryptedPersonalBlob
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `
				INSERT INTO encrypted_personal_blobs (
					id, server_id, owner_user_id, kind, object_id, revision, aad_metadata, ciphertext, wrapped_keys_json
				)
				VALUES ($1, $2, $3, $4, $5, 1, $6::jsonb, $7, $8::jsonb)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, server_id, owner_user_id, kind, object_id, revision,
				          aad_metadata, ciphertext, wrapped_keys_json, created_at, updated_at, deleted_at
			`, id, serverID, userID, in.Kind, objID, []byte(aad), in.Ciphertext, []byte(wrapped))
		} else {
			row = tx.QueryRowContext(ctx, `
				UPDATE encrypted_personal_blobs
				SET kind = $4,
					object_id = $5,
					revision = revision + 1,
					aad_metadata = $6::jsonb,
					ciphertext = $7,
					wrapped_keys_json = $8::jsonb,
					deleted_at = NULL,
					updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $9
				RETURNING id, server_id, owner_user_id, kind, object_id, revision,
				          aad_metadata, ciphertext, wrapped_keys_json, created_at, updated_at, deleted_at
			`, id, userID, serverID, in.Kind, objID, []byte(aad), in.Ciphertext, []byte(wrapped), in.ExpectedRevision)
		}
		b, scanErr := scanEncryptedBlob(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanEncryptedBlob(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, kind, object_id, revision,
				       aad_metadata, ciphertext, wrapped_keys_json, created_at, updated_at, deleted_at
				FROM encrypted_personal_blobs WHERE id = $1
			`, id))
			if errors.Is(curErr, sql.ErrNoRows) {
				return ErrVaultNotFound
			}
			if curErr != nil {
				return curErr
			}
			if cur.OwnerUserID != userID || cur.ServerID != serverID {
				return ErrVaultForbidden
			}
			out = cur
			return ErrVaultConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = b
		return nil
	})
	return out, err
}

func (db *Database) DeleteEncryptedPersonalBlob(ctx context.Context, userID, deviceID, blobID string, expectedRevision int64) (*EncryptedPersonalBlob, error) {
	blobID = strings.TrimSpace(blobID)
	if blobID == "" || expectedRevision < 1 {
		return nil, ErrVaultInvalid
	}
	var out *EncryptedPersonalBlob
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		row := tx.QueryRowContext(ctx, `
			UPDATE encrypted_personal_blobs
			SET deleted_at = now(), revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $4 AND deleted_at IS NULL
			RETURNING id, server_id, owner_user_id, kind, object_id, revision,
			          aad_metadata, ciphertext, wrapped_keys_json, created_at, updated_at, deleted_at
		`, blobID, userID, serverID, expectedRevision)
		b, scanErr := scanEncryptedBlob(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanEncryptedBlob(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, kind, object_id, revision,
				       aad_metadata, ciphertext, wrapped_keys_json, created_at, updated_at, deleted_at
				FROM encrypted_personal_blobs WHERE id = $1
			`, blobID))
			if errors.Is(curErr, sql.ErrNoRows) {
				return ErrVaultNotFound
			}
			if curErr != nil {
				return curErr
			}
			if cur.OwnerUserID != userID || cur.ServerID != serverID {
				return ErrVaultForbidden
			}
			out = cur
			return ErrVaultConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = b
		return nil
	})
	return out, err
}
