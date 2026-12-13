package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrMemoryConflict = errors.New("memory file version conflict")
	ErrMemoryInvalid  = errors.New("invalid memory file name or owner")
	ErrMemoryNotFound = errors.New("memory file not found")
)

type ChannelMemoryFile struct {
	ID             string `json:"id"`
	SpaceID        string `json:"space_id"`
	ChannelID      string `json:"channel_id"`
	OwnerHandle    string `json:"owner_handle"`
	Name           string `json:"name"`
	Path           string `json:"path"`
	Content        string `json:"content"`
	UpdatedBy      string `json:"updated_by"`
	UpdatedByName  string `json:"updated_by_name"`
	UpdatedByAgent string `json:"updated_by_agent"`
	Version        int64  `json:"version"`
	UpdatedAt      string `json:"updated_at"`
}

type PutChannelMemoryInput struct {
	SpaceID         string
	ChannelID       string
	OwnerHandle     string
	Name            string
	Content         string
	UserID          string
	UserName        string
	AgentName       string
	ExpectedVersion *int64
}

func MemoryFilePath(ownerHandle, name string) string {
	if ownerHandle == "" {
		return "memory/" + name
	}
	return "memory/" + ownerHandle + "/" + name
}

func ValidMemoryFileName(name string) bool {
	if len(name) < 4 || len(name) > 124 || !strings.HasSuffix(strings.ToLower(name), ".md") {
		return false
	}
	if strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		return false
	}
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if !ok || (i == 0 && (r == '.' || r == '-' || r == '_')) {
			return false
		}
	}
	return true
}

func ValidMemoryOwnerHandle(owner string) bool {
	if owner == "" {
		return true
	}
	if len(owner) > 64 {
		return false
	}
	for i, r := range owner {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if !ok || (i == 0 && (r == '.' || r == '-' || r == '_')) {
			return false
		}
	}
	return true
}

func channelMemoryAccessTx(ctx context.Context, tx *sql.Tx, userID, spaceID, channelID string, write bool) error {
	permissions, kind, err := channelPermissionsTx(ctx, tx, userID, spaceID, channelID)
	if errors.Is(err, ErrSpaceForbidden) {
		return ErrSpaceNotFound
	}
	if err != nil {
		return err
	}
	if !permissions.Has(PermissionMessagesRead) {
		return ErrSpaceNotFound
	}
	if kind == ChannelKindAgent {
		reader, err := agentChannelReaderTx(ctx, tx, userID, channelID)
		if err != nil {
			return err
		}
		if !reader {
			return ErrSpaceNotFound
		}
	}
	if write && !permissions.Has(PermissionMessagesWrite) {
		return ErrSpaceForbidden
	}
	return nil
}

func (db *Database) ListChannelMemory(ctx context.Context, userID, spaceID, channelID string) ([]ChannelMemoryFile, error) {
	var files []ChannelMemoryFile
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := channelMemoryAccessTx(ctx, tx, userID, spaceID, channelID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, space_id, COALESCE(channel_id, ''), owner_handle, name, content, updated_by, updated_by_name, updated_by_agent, version, updated_at
			FROM space_memory_files
			WHERE space_id = $1 AND (channel_id IS NULL OR channel_id = $2)
			ORDER BY (channel_id IS NULL) DESC, owner_handle ASC, (name = 'SPACE.md' OR name = 'MEMORY.md') DESC, name ASC`,
			spaceID, channelID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f ChannelMemoryFile
			var updatedAt time.Time
			if err := rows.Scan(
				&f.ID, &f.SpaceID, &f.ChannelID, &f.OwnerHandle, &f.Name, &f.Content,
				&f.UpdatedBy, &f.UpdatedByName, &f.UpdatedByAgent, &f.Version, &updatedAt,
			); err != nil {
				return err
			}
			f.Path = MemoryFilePath(f.OwnerHandle, f.Name)
			f.UpdatedAt = updatedAt.UTC().Format(time.RFC3339)
			files = append(files, f)
		}
		return rows.Err()
	})
	if files == nil {
		files = []ChannelMemoryFile{}
	}
	return files, err
}

func (db *Database) PutChannelMemory(ctx context.Context, in PutChannelMemoryInput) (ChannelMemoryFile, error) {
	name := strings.TrimSpace(in.Name)
	owner := strings.ToLower(strings.TrimSpace(in.OwnerHandle))
	if !ValidMemoryFileName(name) || !ValidMemoryOwnerHandle(owner) {
		return ChannelMemoryFile{}, ErrMemoryInvalid
	}
	routeChannelID := strings.TrimSpace(in.ChannelID)
	channelID := routeChannelID
	if owner == "" {
		channelID = ""
	}
	var saved ChannelMemoryFile
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := channelMemoryAccessTx(ctx, tx, in.UserID, in.SpaceID, routeChannelID, owner != ""); err != nil {
			return err
		}
		var existingID string
		var existingVersion int64
		err := tx.QueryRowContext(ctx, `
			SELECT id, version FROM space_memory_files
			WHERE space_id = $1 AND channel_id IS NOT DISTINCT FROM NULLIF($2, '') AND owner_handle = $3 AND name = $4`,
			in.SpaceID, channelID, owner, name).Scan(&existingID, &existingVersion)
		now := time.Now().UTC()
		if errors.Is(err, sql.ErrNoRows) {
			if in.ExpectedVersion != nil && *in.ExpectedVersion != 0 {
				return ErrMemoryConflict
			}
			id := "mem_" + uuid.NewString()
			_, err = tx.ExecContext(ctx, `
				INSERT INTO space_memory_files (id, space_id, channel_id, owner_handle, name, content, updated_by, updated_by_name, updated_by_agent, version, updated_at)
				VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8, $9, 1, $10)`,
				id, in.SpaceID, channelID, owner, name, in.Content, in.UserID, in.UserName, in.AgentName, now)
			if err != nil {
				return err
			}
			saved = ChannelMemoryFile{
				ID: id, SpaceID: in.SpaceID, ChannelID: channelID, OwnerHandle: owner, Name: name,
				Path: MemoryFilePath(owner, name), Content: in.Content, UpdatedBy: in.UserID,
				UpdatedByName: in.UserName, UpdatedByAgent: in.AgentName, Version: 1, UpdatedAt: now.Format(time.RFC3339),
			}
			return nil
		}
		if err != nil {
			return err
		}
		if in.ExpectedVersion != nil && *in.ExpectedVersion != existingVersion {
			return ErrMemoryConflict
		}
		nextVersion := existingVersion + 1
		_, err = tx.ExecContext(ctx, `
			UPDATE space_memory_files
			SET content = $1, updated_by = $2, updated_by_name = $3, updated_by_agent = $4, version = $5, updated_at = $6
			WHERE id = $7`,
			in.Content, in.UserID, in.UserName, in.AgentName, nextVersion, now, existingID)
		if err != nil {
			return err
		}
		saved = ChannelMemoryFile{
			ID: existingID, SpaceID: in.SpaceID, ChannelID: channelID, OwnerHandle: owner, Name: name,
			Path: MemoryFilePath(owner, name), Content: in.Content, UpdatedBy: in.UserID,
			UpdatedByName: in.UserName, UpdatedByAgent: in.AgentName, Version: nextVersion, UpdatedAt: now.Format(time.RFC3339),
		}
		return nil
	})
	return saved, err
}

func (db *Database) DeleteChannelMemory(ctx context.Context, userID, spaceID, channelID, ownerHandle, name string) error {
	name = strings.TrimSpace(name)
	owner := strings.ToLower(strings.TrimSpace(ownerHandle))
	if !ValidMemoryFileName(name) || !ValidMemoryOwnerHandle(owner) {
		return ErrMemoryInvalid
	}
	fileChannelID := channelID
	if owner == "" {
		fileChannelID = ""
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := channelMemoryAccessTx(ctx, tx, userID, spaceID, channelID, owner != ""); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			DELETE FROM space_memory_files
			WHERE space_id = $1 AND channel_id IS NOT DISTINCT FROM NULLIF($2, '') AND owner_handle = $3 AND name = $4`,
			spaceID, fileChannelID, owner, name)
		if err != nil {
			return err
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			return ErrMemoryNotFound
		}
		return nil
	})
}
