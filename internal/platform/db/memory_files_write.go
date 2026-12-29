package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

var (
	validMemoryWriterKinds = map[string]bool{"user": true, "bot": true}
	validMemoryOrigins     = map[string]bool{"you": true, "agent": true, "website": true, "teammate": true}
)

func memorySpaceLockTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"memory_files:"+userID+":"+spaceID)
	return err
}

func checkMemorySpaceQuotaTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, addFiles int, byteDelta int) error {
	var fileCount int
	var totalBytes int64
	if err := tx.QueryRowContext(ctx, `
		SELECT count(*), COALESCE(sum(byte_size), 0)
		FROM memory_files
		WHERE owner_user_id = $1 AND space_id = $2 AND trashed_at IS NULL AND departed_at IS NULL
	`, userID, spaceID).Scan(&fileCount, &totalBytes); err != nil {
		return err
	}
	if fileCount+addFiles > MaxMemoryFilesPerSpace {
		return ErrMemoryQuotaExceeded
	}
	if totalBytes+int64(byteDelta) > MaxMemorySpaceBytes {
		return ErrMemoryQuotaExceeded
	}
	return nil
}

func recordMemoryFileVersionTx(ctx context.Context, tx *sql.Tx, file *MemoryFile) error {
	versionID := "mfv_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO memory_file_versions (
			id, file_id, owner_user_id, version, path, content, writer_kind, writer_id, origin, source_detail
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
	`, versionID, file.ID, file.OwnerUserID, file.Version, file.Path, file.Content,
		file.LastWriterKind, file.LastWriterID, file.Origin, file.SourceDetail); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
		DELETE FROM memory_file_versions
		WHERE file_id = $1
		  AND version NOT IN (
		      SELECT version FROM memory_file_versions
		      WHERE file_id = $1
		      ORDER BY version DESC
		      LIMIT $2
		  )
	`, file.ID, MaxMemoryVersionsRetained)
	return err
}

func loadMemoryFileForUpdateTx(ctx context.Context, tx *sql.Tx, serverID, fileID string) (*MemoryFile, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT `+memoryFileSelectCols+`
		FROM memory_files mf
		JOIN users u ON u.id = mf.owner_user_id
		WHERE mf.id = $1 AND mf.server_id = $2
		FOR UPDATE OF mf
	`, fileID, serverID)
	f, err := scanMemoryFile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrMemoryNotFound
	}
	return f, err
}

func resolveNextOrigin(cur *MemoryFile, incomingOrigin, writerKind string) string {
	if incomingOrigin == "website" || incomingOrigin == "teammate" {
		return incomingOrigin
	}
	if cur.Origin == "website" || cur.Origin == "teammate" {
		if !cur.IsChecked || writerKind == "bot" {
			return cur.Origin
		}
		if incomingOrigin == "you" {
			return "you"
		}
		return cur.Origin
	}
	if incomingOrigin != "" {
		return incomingOrigin
	}
	return cur.Origin
}

func (db *Database) WriteMemoryFile(ctx context.Context, userID string, in WriteMemoryFileInput) (*MemoryFile, bool, error) {
	spaceID := strings.TrimSpace(in.SpaceID)
	fileID := strings.TrimSpace(in.FileID)
	path, err := ValidateMemoryPath(in.Path)
	if err != nil {
		return nil, false, err
	}
	if len(in.Content) > MaxMemoryFileBytes {
		return nil, false, ErrMemoryFileTooLarge
	}
	if ContainsMemorySecret(in.Content) || ContainsMemorySecret(path) {
		return nil, false, ErrMemorySecretDetected
	}
	writerKind := strings.TrimSpace(in.WriterKind)
	if writerKind == "" {
		writerKind = "user"
	}
	if !validMemoryWriterKinds[writerKind] {
		return nil, false, ErrMemoryInvalid
	}
	writerID := strings.TrimSpace(in.WriterID)
	if writerID == "" {
		writerID = userID
	}
	origin := strings.TrimSpace(in.Origin)
	if origin == "" {
		if writerKind == "bot" {
			origin = "agent"
		} else {
			origin = "you"
		}
	}
	if !validMemoryOrigins[origin] {
		return nil, false, ErrMemoryInvalid
	}
	sourceDetail := strings.TrimSpace(in.SourceDetail)
	if len(sourceDetail) > MaxMemorySourceDetailLen || in.ExpectedVersion < 0 {
		return nil, false, ErrMemoryInvalid
	}

	var (
		out     *MemoryFile
		created bool
	)
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var cur *MemoryFile
		if fileID != "" {
			cur, err = loadMemoryFileForUpdateTx(ctx, tx, serverID, fileID)
			if err != nil {
				return err
			}
			if cur.OwnerUserID != userID {
				return ErrSpaceForbidden
			}
			if cur.TrashedAt != nil || cur.DepartedAt != nil || cur.SpaceID == nil {
				return ErrMemoryInvalid
			}
			spaceID = *cur.SpaceID
		}
		if spaceID == "" {
			return ErrMemoryInvalid
		}
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := memorySpaceLockTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}

		if cur == nil {
			row := tx.QueryRowContext(ctx, `
				SELECT `+memoryFileSelectCols+`
				FROM memory_files mf
				JOIN users u ON u.id = mf.owner_user_id
				WHERE mf.server_id = $1 AND mf.space_id = $2 AND mf.owner_user_id = $3
				  AND mf.path = $4 AND mf.trashed_at IS NULL AND mf.departed_at IS NULL
				FOR UPDATE OF mf
			`, serverID, spaceID, userID, path)
			existing, scanErr := scanMemoryFile(row)
			if scanErr == nil {
				cur = existing
			} else if !errors.Is(scanErr, sql.ErrNoRows) {
				return scanErr
			}
		}

		if cur == nil {
			if in.ExpectedVersion != 0 {
				return ErrMemoryConflict
			}
			if err := checkMemorySpaceQuotaTx(ctx, tx, userID, spaceID, 1, len(in.Content)); err != nil {
				return err
			}
			newID := "mf_" + uuid.NewString()
			row := tx.QueryRowContext(ctx, `
				WITH inserted AS (
					INSERT INTO memory_files (
						id, server_id, space_id, owner_user_id, path, content, is_public,
						version, last_writer_kind, last_writer_id, origin, source_detail
					) VALUES ($1,$2,$3,$4,$5,$6,false,1,$7,$8,$9,$10)
					RETURNING *
				)
				SELECT `+memoryFileSelectCols+`
				FROM inserted mf JOIN users u ON u.id = mf.owner_user_id
			`, newID, serverID, spaceID, userID, path, in.Content, writerKind, writerID, origin, sourceDetail)
			item, err := scanMemoryFile(row)
			if err != nil {
				return err
			}
			if err := recordMemoryFileVersionTx(ctx, tx, item); err != nil {
				return err
			}
			out = item
			created = true
			return tellMemoryFileTx(ctx, tx, nil, item)
		}

		if access := runAccessFrom(ctx); access != nil && cur.IsPublic {
			if err := allowPublicMemoryWriteTx(ctx, tx, access, spaceID); err != nil {
				return err
			}
		}

		if in.ExpectedVersion == 0 || cur.Version != in.ExpectedVersion {
			out = cur
			return ErrMemoryConflict
		}
		if path != cur.Path {
			var collision bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(
					SELECT 1 FROM memory_files
					WHERE space_id=$1 AND owner_user_id=$2 AND path=$3
					  AND trashed_at IS NULL AND departed_at IS NULL AND id<>$4
				)`, spaceID, userID, path, cur.ID).Scan(&collision); err != nil {
				return err
			}
			if collision {
				out = cur
				return ErrMemoryConflict
			}
		}
		if err := checkMemorySpaceQuotaTx(ctx, tx, userID, spaceID, 0, len(in.Content)-cur.ByteSize); err != nil {
			return err
		}
		nextOrigin := resolveNextOrigin(cur, origin, writerKind)
		nextSource := sourceDetail
		if nextSource == "" {
			nextSource = cur.SourceDetail
		}
		row := tx.QueryRowContext(ctx, `
			WITH updated AS (
				UPDATE memory_files
				SET path = $2,
				    content = $3,
				    version = version + 1,
				    last_writer_kind = $4,
				    last_writer_id = $5,
				    origin = $6,
				    source_detail = $7,
				    updated_at = now()
				WHERE id = $1 AND version = $8
				RETURNING *
			)
			SELECT `+memoryFileSelectCols+`
			FROM updated mf JOIN users u ON u.id = mf.owner_user_id
		`, cur.ID, path, in.Content, writerKind, writerID, nextOrigin, nextSource, cur.Version)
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
	return out, created, err
}
