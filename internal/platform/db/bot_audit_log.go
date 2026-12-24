package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

type OwnerBotAuditEvent struct {
	ID          string          `json:"id"`
	OwnerUserID string          `json:"owner_user_id"`
	BotID       string          `json:"bot_id"`
	JobID       string          `json:"job_id,omitempty"`
	DeviceID    string          `json:"device_id,omitempty"`
	EventKind   string          `json:"event_kind"`
	Summary     string          `json:"summary"`
	DetailsJSON json.RawMessage `json:"details_json"`
	CreatedAt   time.Time       `json:"created_at"`
}

type AppendBotAuditEventInput struct {
	BotID       string
	JobID       string
	DeviceID    string
	EventKind   string
	Summary     string
	DetailsJSON json.RawMessage
}

func (db *Database) AppendBotAuditEvent(ctx context.Context, userID string, in AppendBotAuditEventInput) (*OwnerBotAuditEvent, error) {
	botID := strings.TrimSpace(in.BotID)
	kind := strings.TrimSpace(in.EventKind)
	summary := strings.TrimSpace(in.Summary)
	if botID == "" || kind == "" || summary == "" {
		return nil, ErrOwnerSyncInvalid
	}
	details, ok := normalizeJSONObject(in.DetailsJSON)
	if !ok {
		return nil, ErrOwnerSyncInvalid
	}
	id := "baud_" + uuid.NewString()
	var out *OwnerBotAuditEvent
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var ev OwnerBotAuditEvent
		var raw []byte
		err := tx.QueryRowContext(ctx, `
			INSERT INTO owner_bot_audit_log (id, owner_user_id, bot_id, job_id, device_id, event_kind, summary, details_json)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)
			RETURNING id, owner_user_id, bot_id, job_id, device_id, event_kind, summary, details_json, created_at
		`, id, userID, botID, strings.TrimSpace(in.JobID), strings.TrimSpace(in.DeviceID), kind, summary, string(details)).Scan(
			&ev.ID, &ev.OwnerUserID, &ev.BotID, &ev.JobID, &ev.DeviceID, &ev.EventKind, &ev.Summary, &raw, &ev.CreatedAt)
		if err != nil {
			return err
		}
		ev.DetailsJSON = json.RawMessage(raw)
		out = &ev
		return nil
	})
	return out, err
}

func (db *Database) ListBotAuditEvents(ctx context.Context, userID, botID string, limit int) ([]OwnerBotAuditEvent, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil, ErrOwnerSyncInvalid
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	out := []OwnerBotAuditEvent{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, owner_user_id, bot_id, job_id, device_id, event_kind, summary, details_json, created_at
			FROM owner_bot_audit_log
			WHERE owner_user_id = $1 AND bot_id = $2
			ORDER BY created_at DESC, id DESC LIMIT $3
		`, userID, botID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev OwnerBotAuditEvent
			var raw []byte
			if err := rows.Scan(&ev.ID, &ev.OwnerUserID, &ev.BotID, &ev.JobID, &ev.DeviceID,
				&ev.EventKind, &ev.Summary, &raw, &ev.CreatedAt); err != nil {
				return err
			}
			ev.DetailsJSON = json.RawMessage(raw)
			out = append(out, ev)
		}
		return rows.Err()
	})
	return out, err
}
