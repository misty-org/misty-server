package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

type OwnerMemoryItem struct {
	ID           string     `json:"id"`
	ServerID     string     `json:"server_id"`
	OwnerUserID  string     `json:"owner_user_id"`
	BlobID       string     `json:"blob_id"`
	Visibility   string     `json:"visibility"`
	SourceRef    string     `json:"source_ref"`
	Revision     int64      `json:"revision"`
	SupersededBy *string    `json:"superseded_by,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	DeletedAt    *time.Time `json:"deleted_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type CreateOwnerMemoryItemInput struct {
	ID        string
	BlobID    string
	SourceRef string
	ExpiresAt *time.Time
}

type UpdateOwnerMemoryItemInput struct {
	BlobID           *string
	SupersededBy     *string
	ExpiresAt        *time.Time
	ClearExpiresAt   bool
	ExpectedRevision int64
}

type ListOwnerMemoryFilter struct {
	IncludeDeleted    bool
	IncludeSuperseded bool
	IncludeExpired    bool
	SourceRef         string
}

func scanOwnerMemoryItem(scanner interface{ Scan(...any) error }) (*OwnerMemoryItem, error) {
	var (
		item         OwnerMemoryItem
		supersededBy sql.NullString
		expiresAt    sql.NullTime
		deletedAt    sql.NullTime
	)
	if err := scanner.Scan(
		&item.ID, &item.ServerID, &item.OwnerUserID, &item.BlobID, &item.Visibility,
		&item.SourceRef, &item.Revision, &supersededBy, &expiresAt, &deletedAt,
		&item.CreatedAt, &item.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if supersededBy.Valid && supersededBy.String != "" {
		s := supersededBy.String
		item.SupersededBy = &s
	}
	if expiresAt.Valid {
		t := expiresAt.Time.UTC()
		item.ExpiresAt = &t
	}
	if deletedAt.Valid {
		t := deletedAt.Time.UTC()
		item.DeletedAt = &t
	}
	return &item, nil
}

func requireOwnerMemoryBlobTx(ctx context.Context, tx *sql.Tx, userID, serverID, blobID string) error {
	var exists int
	err := tx.QueryRowContext(ctx, `
		SELECT 1 FROM encrypted_personal_blobs
		WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND kind = 'memory' AND deleted_at IS NULL
	`, blobID, userID, serverID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrVaultNotFound
	}
	return err
}

func (db *Database) ListOwnerMemoryItems(ctx context.Context, userID, deviceID string, filter ListOwnerMemoryFilter) ([]OwnerMemoryItem, error) {
	out := []OwnerMemoryItem{}
	sourceRef := strings.TrimSpace(filter.SourceRef)
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, blob_id, visibility, source_ref,
			       revision, superseded_by, expires_at, deleted_at, created_at, updated_at
			FROM owner_memory_items
			WHERE owner_user_id = $1
			  AND server_id = $2
			  AND ($3 = '' OR source_ref = $3)
			  AND ($4 OR deleted_at IS NULL)
			  AND ($5 OR superseded_by IS NULL)
			  AND ($6 OR expires_at IS NULL OR expires_at > now())
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID, sourceRef, filter.IncludeDeleted, filter.IncludeSuperseded, filter.IncludeExpired)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanOwnerMemoryItem(rows)
			if err != nil {
				return err
			}
			out = append(out, *item)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) GetOwnerMemoryItem(ctx context.Context, userID, deviceID, memoryID string) (*OwnerMemoryItem, error) {
	memoryID = strings.TrimSpace(memoryID)
	if memoryID == "" {
		return nil, ErrVaultInvalid
	}
	var out *OwnerMemoryItem
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		row := tx.QueryRowContext(ctx, `
			SELECT id, server_id, owner_user_id, blob_id, visibility, source_ref,
			       revision, superseded_by, expires_at, deleted_at, created_at, updated_at
			FROM owner_memory_items
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND deleted_at IS NULL
		`, memoryID, userID, serverID)
		item, err := scanOwnerMemoryItem(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVaultNotFound
		}
		if err != nil {
			return err
		}
		out = item
		return nil
	})
	return out, err
}

func (db *Database) CreateOwnerMemoryItem(ctx context.Context, userID, deviceID string, in CreateOwnerMemoryItemInput) (*OwnerMemoryItem, bool, error) {
	blobID := strings.TrimSpace(in.BlobID)
	sourceRef := strings.TrimSpace(in.SourceRef)
	id := strings.TrimSpace(in.ID)
	if blobID == "" || len(blobID) > 128 || len(id) > 128 || len(sourceRef) > 512 {
		return nil, false, ErrVaultInvalid
	}
	if id == "" {
		id = "omem_" + uuid.NewString()
	}

	var (
		out     *OwnerMemoryItem
		created bool
	)
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if err := requireOwnerMemoryBlobTx(ctx, tx, userID, serverID, blobID); err != nil {
			return err
		}
		if sourceRef != "" {
			existingRow := tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, blob_id, visibility, source_ref,
				       revision, superseded_by, expires_at, deleted_at, created_at, updated_at
				FROM owner_memory_items
				WHERE owner_user_id = $1
				  AND server_id = $2
				  AND source_ref = $3
				  AND deleted_at IS NULL
				  AND superseded_by IS NULL
				ORDER BY created_at ASC, id ASC
				LIMIT 1
			`, userID, serverID, sourceRef)
			existing, scanErr := scanOwnerMemoryItem(existingRow)
			if scanErr == nil {
				out = existing
				created = false
				return nil
			}
			if !errors.Is(scanErr, sql.ErrNoRows) {
				return scanErr
			}
		}

		var expiresArg any
		if in.ExpiresAt != nil {
			expiresArg = in.ExpiresAt.UTC()
		}
		row := tx.QueryRowContext(ctx, `
			INSERT INTO owner_memory_items (
				id, server_id, owner_user_id, blob_id, visibility, source_ref, revision, expires_at
			)
			VALUES ($1, $2, $3, $4, 'private', $5, 1, $6)
			ON CONFLICT (id) DO NOTHING
			RETURNING id, server_id, owner_user_id, blob_id, visibility, source_ref,
			          revision, superseded_by, expires_at, deleted_at, created_at, updated_at
		`, id, serverID, userID, blobID, sourceRef, expiresArg)
		item, scanErr := scanOwnerMemoryItem(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerMemoryItem(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, blob_id, visibility, source_ref,
				       revision, superseded_by, expires_at, deleted_at, created_at, updated_at
				FROM owner_memory_items WHERE id = $1
			`, id))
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
		out = item
		created = true
		return nil
	})
	return out, created, err
}

func (db *Database) UpdateOwnerMemoryItem(ctx context.Context, userID, deviceID, memoryID string, in UpdateOwnerMemoryItemInput) (*OwnerMemoryItem, error) {
	memoryID = strings.TrimSpace(memoryID)
	if memoryID == "" || in.ExpectedRevision < 0 {
		return nil, ErrVaultInvalid
	}
	var out *OwnerMemoryItem
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		cur, err := scanOwnerMemoryItem(tx.QueryRowContext(ctx, `
			SELECT id, server_id, owner_user_id, blob_id, visibility, source_ref,
			       revision, superseded_by, expires_at, deleted_at, created_at, updated_at
			FROM owner_memory_items
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND deleted_at IS NULL
		`, memoryID, userID, serverID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVaultNotFound
		}
		if err != nil {
			return err
		}
		if in.ExpectedRevision > 0 && cur.Revision != in.ExpectedRevision {
			out = cur
			return ErrVaultConflict
		}

		nextBlobID := cur.BlobID
		if in.BlobID != nil {
			trimmed := strings.TrimSpace(*in.BlobID)
			if trimmed == "" || len(trimmed) > 128 {
				return ErrVaultInvalid
			}
			if err := requireOwnerMemoryBlobTx(ctx, tx, userID, serverID, trimmed); err != nil {
				return err
			}
			nextBlobID = trimmed
		}

		var nextSuperseded any
		if cur.SupersededBy != nil {
			nextSuperseded = *cur.SupersededBy
		}
		if in.SupersededBy != nil {
			trimmed := strings.TrimSpace(*in.SupersededBy)
			if trimmed == "" {
				nextSuperseded = nil
			} else {
				if len(trimmed) > 128 {
					return ErrVaultInvalid
				}
				nextSuperseded = trimmed
			}
		}

		var nextExpires any
		if cur.ExpiresAt != nil {
			nextExpires = cur.ExpiresAt.UTC()
		}
		if in.ClearExpiresAt {
			nextExpires = nil
		} else if in.ExpiresAt != nil {
			nextExpires = in.ExpiresAt.UTC()
		}

		row := tx.QueryRowContext(ctx, `
			UPDATE owner_memory_items
			SET blob_id = $4,
				superseded_by = $5,
				expires_at = $6,
				revision = revision + 1,
				updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND deleted_at IS NULL AND revision = $7
			RETURNING id, server_id, owner_user_id, blob_id, visibility, source_ref,
			          revision, superseded_by, expires_at, deleted_at, created_at, updated_at
		`, memoryID, userID, serverID, nextBlobID, nextSuperseded, nextExpires, cur.Revision)
		updated, scanErr := scanOwnerMemoryItem(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			out = cur
			return ErrVaultConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = updated
		return nil
	})
	return out, err
}

func (db *Database) DeleteOwnerMemoryItem(ctx context.Context, userID, deviceID, memoryID string) (*OwnerMemoryItem, error) {
	memoryID = strings.TrimSpace(memoryID)
	if memoryID == "" {
		return nil, ErrVaultInvalid
	}
	var out *OwnerMemoryItem
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := requireActiveDeviceKeyTx(ctx, tx, userID, deviceID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		row := tx.QueryRowContext(ctx, `
			UPDATE owner_memory_items
			SET deleted_at = now(), revision = revision + 1, updated_at = now()
			WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND deleted_at IS NULL
			RETURNING id, server_id, owner_user_id, blob_id, visibility, source_ref,
			          revision, superseded_by, expires_at, deleted_at, created_at, updated_at
		`, memoryID, userID, serverID)
		item, err := scanOwnerMemoryItem(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVaultNotFound
		}
		if err != nil {
			return err
		}
		out = item
		return nil
	})
	return out, err
}
