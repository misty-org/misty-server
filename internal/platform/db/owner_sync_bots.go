package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type OwnerBot struct {
	ID           string     `json:"id"`
	ServerID     string     `json:"server_id"`
	OwnerUserID  string     `json:"owner_user_id"`
	HomeDeviceID string     `json:"home_device_id"`
	Name         string     `json:"name"`
	Avatar       string     `json:"avatar"`
	ThreadID     string     `json:"thread_id"`
	Revision     int64      `json:"revision"`
	ArchivedAt   *time.Time `json:"archived_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type PutOwnerBotInput struct {
	ID               string
	HomeDeviceID     string
	Name             string
	Avatar           string
	ThreadID         string
	ExpectedRevision int64
	Archived         *bool
}

func scanOwnerBot(scanner interface{ Scan(...any) error }) (*OwnerBot, error) {
	var (
		b          OwnerBot
		archivedAt sql.NullTime
	)
	if err := scanner.Scan(
		&b.ID, &b.ServerID, &b.OwnerUserID, &b.HomeDeviceID, &b.Name, &b.Avatar,
		&b.ThreadID, &b.Revision, &archivedAt, &b.CreatedAt, &b.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if archivedAt.Valid {
		t := archivedAt.Time
		b.ArchivedAt = &t
	}
	return &b, nil
}

func (db *Database) ListOwnerBots(ctx context.Context, userID string) ([]OwnerBot, error) {
	out := []OwnerBot{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at, created_at, updated_at
			FROM owner_bots
			WHERE owner_user_id = $1 AND server_id = $2
			ORDER BY updated_at DESC, id ASC
		`, userID, serverID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			b, err := scanOwnerBot(rows)
			if err != nil {
				return err
			}
			out = append(out, *b)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertOwnerBot(ctx context.Context, userID string, in PutOwnerBotInput) (*OwnerBot, error) {
	id := strings.TrimSpace(in.ID)
	homeDevice := strings.TrimSpace(in.HomeDeviceID)
	name := strings.TrimSpace(in.Name)
	threadID := strings.TrimSpace(in.ThreadID)
	if id == "" || len(id) > 128 || homeDevice == "" || len(homeDevice) > 128 ||
		name == "" || len(name) > 256 || threadID == "" || len(threadID) > 128 || in.ExpectedRevision < 0 {
		return nil, ErrOwnerSyncInvalid
	}
	var out *OwnerBot
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var archivedArg any
		if in.Archived != nil && *in.Archived {
			archivedArg = time.Now().UTC()
		}
		var row *sql.Row
		if in.ExpectedRevision == 0 {
			row = tx.QueryRowContext(ctx, `
				INSERT INTO owner_bots (id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8)
				ON CONFLICT (id) DO NOTHING
				RETURNING id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at, created_at, updated_at
			`, id, serverID, userID, homeDevice, name, in.Avatar, threadID, archivedArg)
		} else {
			setArchived := in.Archived != nil
			archiveVal := setArchived && *in.Archived
			row = tx.QueryRowContext(ctx, `
				UPDATE owner_bots
				SET home_device_id = $4,
					name = $5,
					avatar = $6,
					thread_id = $7,
					revision = revision + 1,
					archived_at = CASE
						WHEN $9 = false THEN archived_at
						WHEN $10 = true THEN COALESCE(archived_at, now())
						ELSE NULL
					END,
					updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $8
				RETURNING id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at, created_at, updated_at
			`, id, userID, serverID, homeDevice, name, in.Avatar, threadID, in.ExpectedRevision, setArchived, archiveVal)
		}
		b, scanErr := scanOwnerBot(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerBot(tx.QueryRowContext(ctx, `
				SELECT id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, revision, archived_at, created_at, updated_at
				FROM owner_bots WHERE id = $1
			`, id))
			if errors.Is(curErr, sql.ErrNoRows) {
				return ErrOwnerSyncNotFound
			}
			if curErr != nil {
				return curErr
			}
			if cur.OwnerUserID != userID || cur.ServerID != serverID {
				return ErrOwnerSyncForbidden
			}
			out = cur
			return ErrOwnerSyncConflict
		}
		if scanErr != nil {
			return scanErr
		}
		out = b
		return nil
	})
	return out, err
}
