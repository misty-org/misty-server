package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

func (db *Database) CheckMemoryFile(ctx context.Context, userID, fileID string, expectedVersion int64) (*MemoryFile, error) {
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
				SET checked_version = version,
				    checked_at = now(),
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

func (db *Database) SetMemoryFilePublic(ctx context.Context, userID, fileID string, expectedVersion int64, isPublic bool) (*MemoryFile, error) {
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
		if cur.TrashedAt != nil || cur.DepartedAt != nil || cur.SpaceID == nil {
			return ErrMemoryInvalid
		}
		if cur.OwnerUserID == userID {
			if _, err := requireSpaceMemberTx(ctx, tx, *cur.SpaceID, userID); err != nil {
				return err
			}
		} else {
			if isPublic || !cur.IsPublic {
				return ErrSpaceForbidden
			}
			if err := requireSpaceOwnerTx(ctx, tx, *cur.SpaceID, userID); err != nil {
				return err
			}
		}
		if cur.Version != expectedVersion {
			out = cur
			return ErrMemoryConflict
		}
		row := tx.QueryRowContext(ctx, `
			WITH updated AS (
				UPDATE memory_files
				SET is_public = $2,
				    version = version + 1,
				    checked_version = CASE WHEN checked_version = version THEN version + 1 ELSE checked_version END,
				    updated_at = now()
				WHERE id = $1 AND version = $3
				RETURNING *
			)
			SELECT `+memoryFileSelectCols+`
			FROM updated mf JOIN users u ON u.id = mf.owner_user_id
		`, cur.ID, isPublic, cur.Version)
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

func (db *Database) MakeFolderAllPrivate(ctx context.Context, userID, spaceID, rawPrefix string) (int64, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return 0, ErrMemoryInvalid
	}
	prefix, err := ValidateMemoryPrefix(rawPrefix)
	if err != nil {
		return 0, err
	}
	prefixLike := ""
	if prefix != "" {
		prefixLike = escapeLikePrefix(prefix) + "/%"
	}
	var updated int64
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE memory_files
			SET is_public = false,
			    version = version + 1,
			    checked_version = CASE WHEN checked_version = version THEN version + 1 ELSE checked_version END,
			    updated_at = now()
			WHERE server_id = $1 AND owner_user_id = $2 AND space_id = $3
			  AND is_public = true AND trashed_at IS NULL AND departed_at IS NULL
			  AND ($4 = '' OR path = $4 OR path LIKE $5 ESCAPE '\')
		`, serverID, userID, spaceID, prefix, prefixLike)
		if err != nil {
			return err
		}
		if updated, err = res.RowsAffected(); err != nil || updated == 0 {
			return err
		}
		if err := tellMemoryOwnerTx(ctx, tx, userID, ""); err != nil {
			return err
		}
		return tellMemoryReadersTx(ctx, tx, spaceID, userID, "")
	})
	return updated, err
}

func (db *Database) MoveMemoryFile(ctx context.Context, userID, fileID, targetSpaceID, targetPath string, expectedVersion int64) (*MemoryFile, error) {
	fileID = strings.TrimSpace(fileID)
	targetSpaceID = strings.TrimSpace(targetSpaceID)
	if fileID == "" || targetSpaceID == "" || expectedVersion < 1 {
		return nil, ErrMemoryInvalid
	}
	path, err := ValidateMemoryPath(targetPath)
	if err != nil {
		return nil, err
	}
	if ContainsMemorySecret(path) {
		return nil, ErrMemorySecretDetected
	}
	var out *MemoryFile
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := requireSpaceMemberTx(ctx, tx, targetSpaceID, userID); err != nil {
			return err
		}
		if err := memorySpaceLockTx(ctx, tx, userID, targetSpaceID); err != nil {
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
		sameActiveSpace := cur.SpaceID != nil && *cur.SpaceID == targetSpaceID && cur.DepartedAt == nil
		if !sameActiveSpace {
			if err := checkMemorySpaceQuotaTx(ctx, tx, userID, targetSpaceID, 1, cur.ByteSize); err != nil {
				return err
			}
		}
		var collision bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM memory_files
				WHERE space_id=$1 AND owner_user_id=$2 AND path=$3
				  AND trashed_at IS NULL AND departed_at IS NULL AND id<>$4
			)`, targetSpaceID, userID, path, cur.ID).Scan(&collision); err != nil {
			return err
		}
		if collision {
			out = cur
			return ErrMemoryConflict
		}
		nextPublic := cur.IsPublic
		if !sameActiveSpace {
			nextPublic = false
		}
		row := tx.QueryRowContext(ctx, `
			WITH updated AS (
				UPDATE memory_files
				SET space_id = $2,
				    path = $3,
				    is_public = $4,
				    departed_at = NULL,
				    move_deadline_at = NULL,
				    version = version + 1,
				    checked_version = CASE WHEN checked_version = version THEN version + 1 ELSE checked_version END,
				    updated_at = now()
				WHERE id = $1 AND version = $5
				RETURNING *
			)
			SELECT `+memoryFileSelectCols+`
			FROM updated mf JOIN users u ON u.id = mf.owner_user_id
		`, cur.ID, targetSpaceID, path, nextPublic, cur.Version)
		updated, err := scanMemoryFile(row)
		if errors.Is(err, sql.ErrNoRows) {
			out = cur
			return ErrMemoryConflict
		}
		if err != nil {
			return err
		}
		if err := recordMemoryFileVersionTx(ctx, tx, updated); err != nil {
			return err
		}
		out = updated
		return tellMemoryFileTx(ctx, tx, cur, updated)
	})
	return out, err
}
