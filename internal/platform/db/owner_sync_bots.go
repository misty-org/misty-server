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
	Provider     string     `json:"provider"`
	Model        string     `json:"model"`
	Instructions string     `json:"instructions"`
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
	Provider         string
	Model            string
	Instructions     string
	ExpectedRevision int64
	Archived         *bool
}

const (
	// AccountTopicBot says that one of the owner's Bots changed. Its ID is the Bot's.
	AccountTopicBot = "bot"

	maxOwnerBotInstructions = 32 << 10

	ownerBotColumns = `id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, provider, model, instructions, revision, archived_at, created_at, updated_at`
)

func scanOwnerBot(scanner interface{ Scan(...any) error }) (*OwnerBot, error) {
	var (
		b          OwnerBot
		archivedAt sql.NullTime
	)
	if err := scanner.Scan(
		&b.ID, &b.ServerID, &b.OwnerUserID, &b.HomeDeviceID, &b.Name, &b.Avatar,
		&b.ThreadID, &b.Provider, &b.Model, &b.Instructions, &b.Revision, &archivedAt, &b.CreatedAt, &b.UpdatedAt,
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
			SELECT `+ownerBotColumns+`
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
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	model := strings.TrimSpace(in.Model)
	instructions := strings.TrimSpace(in.Instructions)
	if id == "" || len(id) > 128 || homeDevice == "" || len(homeDevice) > 128 ||
		name == "" || len(name) > 256 || threadID == "" || len(threadID) > 128 || in.ExpectedRevision < 0 ||
		provider == "" || len(provider) > 64 || len(model) > 256 || len(instructions) > maxOwnerBotInstructions {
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
				INSERT INTO owner_bots (id, server_id, owner_user_id, home_device_id, name, avatar, thread_id, provider, model, instructions, revision, archived_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1, $11)
				ON CONFLICT (id) DO NOTHING
				RETURNING `+ownerBotColumns+`
			`, id, serverID, userID, homeDevice, name, in.Avatar, threadID, provider, model, instructions, archivedArg)
		} else {
			setArchived := in.Archived != nil
			archiveVal := setArchived && *in.Archived
			row = tx.QueryRowContext(ctx, `
				UPDATE owner_bots
				SET home_device_id = $4,
					name = $5,
					avatar = $6,
					thread_id = $7,
					provider = $11,
					model = $12,
					instructions = $13,
					revision = revision + 1,
					archived_at = CASE
						WHEN $9 = false THEN archived_at
						WHEN $10 = true THEN COALESCE(archived_at, now())
						ELSE NULL
					END,
					updated_at = now()
				WHERE id = $1 AND owner_user_id = $2 AND server_id = $3 AND revision = $8
				RETURNING `+ownerBotColumns+`
			`, id, userID, serverID, homeDevice, name, in.Avatar, threadID, in.ExpectedRevision, setArchived, archiveVal, provider, model, instructions)
		}
		b, scanErr := scanOwnerBot(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			cur, curErr := scanOwnerBot(tx.QueryRowContext(ctx, `
				SELECT `+ownerBotColumns+`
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
		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicBot, ID: id})
	})
	return out, err
}
