package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// MarkSpaceMemoryFilesDepartedTx revokes teammate visibility immediately and gives file owners
// 30 days to move files to another Space (where they arrive private) or delete them.
// Passing userID == "" marks all members' files in spaceID (used when deleting a Space).
func MarkSpaceMemoryFilesDepartedTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	if strings.TrimSpace(spaceID) == "" {
		return nil
	}
	if strings.TrimSpace(userID) == "" {
		_, err := tx.ExecContext(ctx, `
			UPDATE memory_files
			SET is_public = false,
			    departed_at = COALESCE(departed_at, now()),
			    move_deadline_at = COALESCE(move_deadline_at, now() + interval '30 days'),
			    updated_at = now()
			WHERE space_id = $1 AND departed_at IS NULL
		`, spaceID)
		return err
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE memory_files
		SET is_public = false,
		    departed_at = COALESCE(departed_at, now()),
		    move_deadline_at = COALESCE(move_deadline_at, now() + interval '30 days'),
		    updated_at = now()
		WHERE space_id = $1 AND owner_user_id = $2 AND departed_at IS NULL
	`, spaceID, userID)
	return err
}

func (db *Database) TrashMemoryFile(ctx context.Context, userID, fileID string, expectedVersion int64) (*MemoryFile, error) {
	fileID = strings.TrimSpace(fileID)
	if fileID == "" || expectedVersion < 1 {
		return nil, ErrMemoryInvalid
	}
	var out *MemoryFile
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		cur, err := loadMemoryFileForUpdateTx(ctx, tx, serverID, fileID)
		if err != nil {
			return err
		}
		if cur.OwnerUserID != userID {
			return ErrSpaceForbidden
		}
		if cur.TrashedAt != nil {
			return ErrMemoryInvalid
		}
		if cur.Version != expectedVersion {
			out = cur
			return ErrMemoryConflict
		}
		row := tx.QueryRowContext(ctx, `
			WITH updated AS (
				UPDATE memory_files
				SET is_public = false,
				    trashed_at = now(),
				    version = version + 1,
				    updated_at = now()
				WHERE id = $1 AND version = $2
				RETURNING *
			)
			SELECT `+memoryFileSelectCols+`
			FROM updated mf JOIN users u ON u.id = mf.owner_user_id
		`, cur.ID, cur.Version)
		updated, err := scanMemoryFile(row)
		if errors.Is(err, sql.ErrNoRows) {
			out = cur
			return ErrMemoryConflict
		}
		if err != nil {
			return err
		}
		out = updated
		return tellMemoryFileTx(ctx, tx, cur, updated)
	})
	return out, err
}

func (db *Database) RestoreMemoryFile(ctx context.Context, userID, fileID string, expectedVersion int64) (*MemoryFile, error) {
	fileID = strings.TrimSpace(fileID)
	if fileID == "" || expectedVersion < 1 {
		return nil, ErrMemoryInvalid
	}
	var out *MemoryFile
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		cur, err := loadMemoryFileForUpdateTx(ctx, tx, serverID, fileID)
		if err != nil {
			return err
		}
		if cur.OwnerUserID != userID {
			return ErrSpaceForbidden
		}
		if cur.TrashedAt == nil {
			return ErrMemoryInvalid
		}
		if cur.Version != expectedVersion {
			out = cur
			return ErrMemoryConflict
		}

		restoreAsDeparted := cur.SpaceID == nil || cur.DepartedAt != nil
		if !restoreAsDeparted && cur.SpaceID != nil {
			if _, memberErr := requireSpaceMemberTx(ctx, tx, *cur.SpaceID, userID); memberErr != nil {
				restoreAsDeparted = true
			}
		}

		if !restoreAsDeparted && cur.SpaceID != nil {
			if err := memorySpaceLockTx(ctx, tx, userID, *cur.SpaceID); err != nil {
				return err
			}
			var collision bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(
					SELECT 1 FROM memory_files
					WHERE space_id=$1 AND owner_user_id=$2 AND path=$3
					  AND trashed_at IS NULL AND departed_at IS NULL AND id<>$4
				)`, *cur.SpaceID, userID, cur.Path, cur.ID).Scan(&collision); err != nil {
				return err
			}
			if collision {
				out = cur
				return ErrMemoryConflict
			}
			if err := checkMemorySpaceQuotaTx(ctx, tx, userID, *cur.SpaceID, 1, cur.ByteSize); err != nil {
				return err
			}
		}

		// Restored files ALWAYS return as private (is_public = false).
		row := tx.QueryRowContext(ctx, `
			WITH updated AS (
				UPDATE memory_files
				SET is_public = false,
				    trashed_at = NULL,
				    departed_at = CASE WHEN $3 THEN COALESCE(departed_at, now()) ELSE departed_at END,
				    move_deadline_at = CASE WHEN $3 THEN COALESCE(move_deadline_at, now() + interval '30 days') ELSE move_deadline_at END,
				    version = version + 1,
				    updated_at = now()
				WHERE id = $1 AND version = $2
				RETURNING *
			)
			SELECT `+memoryFileSelectCols+`
			FROM updated mf JOIN users u ON u.id = mf.owner_user_id
		`, cur.ID, cur.Version, restoreAsDeparted)
		updated, err := scanMemoryFile(row)
		if errors.Is(err, sql.ErrNoRows) {
			out = cur
			return ErrMemoryConflict
		}
		if err != nil {
			return err
		}
		out = updated
		return tellMemoryFileTx(ctx, tx, cur, updated)
	})
	return out, err
}

func (db *Database) EmptyMemoryTrash(ctx context.Context, userID, spaceID string) (int64, error) {
	spaceID = strings.TrimSpace(spaceID)
	var deleted int64
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM memory_files
			WHERE server_id = $1 AND owner_user_id = $2
			  AND trashed_at IS NOT NULL
			  AND ($3 = '' OR space_id = $3)
		`, serverID, userID, spaceID)
		if err != nil {
			return err
		}
		if deleted, err = res.RowsAffected(); err != nil || deleted == 0 {
			return err
		}
		return tellMemoryOwnerTx(ctx, tx, userID, "")
	})
	return deleted, err
}

func (db *Database) PurgeExpiredMemoryTrashAndDeparted(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 1000 {
		limit = 200
	}
	var deleted int64
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM memory_files
			WHERE id IN (
				SELECT id FROM memory_files
				WHERE (trashed_at IS NOT NULL AND trashed_at <= now() - interval '30 days')
				   OR (departed_at IS NOT NULL AND move_deadline_at IS NOT NULL AND move_deadline_at <= now())
				ORDER BY COALESCE(trashed_at, move_deadline_at) ASC
				LIMIT $1
			)
		`, limit)
		if err != nil {
			return err
		}
		deleted, err = res.RowsAffected()
		return err
	})
	return deleted, err
}
