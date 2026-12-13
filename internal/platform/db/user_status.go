package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

type ChosenStatus struct {
	Chosen          string     `json:"chosen"`
	CustomText      string     `json:"custom_text,omitempty"`
	CustomEmoji     string     `json:"custom_emoji,omitempty"`
	CustomExpiresAt *time.Time `json:"custom_expires_at,omitempty"`
}

func (s ChosenStatus) live(now time.Time) ChosenStatus {
	if s.CustomExpiresAt != nil && !s.CustomExpiresAt.After(now) {
		s.CustomText, s.CustomEmoji, s.CustomExpiresAt = "", "", nil
	}
	return s
}

func chosenStatusTx(ctx context.Context, tx *sql.Tx, userID string) (ChosenStatus, error) {
	out := ChosenStatus{Chosen: "online"}
	var text, emoji sql.NullString
	var expires sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT chosen,custom_text,custom_emoji,custom_expires_at FROM user_status WHERE user_id=$1`, userID).Scan(&out.Chosen, &text, &emoji, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.CustomText, out.CustomEmoji = text.String, emoji.String
	if expires.Valid {
		out.CustomExpiresAt = &expires.Time
	}
	return out.live(time.Now()), nil
}

func (db *Database) ChosenStatuses(ctx context.Context, userIDs []string) (map[string]ChosenStatus, error) {
	out := map[string]ChosenStatus{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		for _, id := range uniqueSpaceIDs(userIDs) {
			status, err := chosenStatusTx(ctx, tx, id)
			if err != nil {
				return err
			}
			out[id] = status
		}
		return nil
	})
	return out, err
}

func (db *Database) SetChosenStatus(ctx context.Context, userID string, status ChosenStatus) (*ChosenStatus, error) {
	return db.SetChosenStatusFields(ctx, userID, status, nil)
}

func (db *Database) SetChosenStatusFields(ctx context.Context, userID string, status ChosenStatus, fields []string) (*ChosenStatus, error) {
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if len(fields) > 0 {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "user-status:"+userID); err != nil {
				return err
			}
			current, err := chosenStatusTx(ctx, tx, userID)
			if err != nil {
				return err
			}
			for _, field := range fields {
				switch field {
				case "chosen":
					current.Chosen = status.Chosen
				case "custom_text":
					current.CustomText = status.CustomText
				case "custom_emoji":
					current.CustomEmoji = status.CustomEmoji
				case "custom_expires_at":
					current.CustomExpiresAt = status.CustomExpiresAt
				}
			}
			status = current
		}
		if status.Chosen != "online" && status.Chosen != "dnd" && status.Chosen != "invisible" {
			return ErrSpaceInvalid
		}
		status.CustomText = strings.TrimSpace(status.CustomText)
		status.CustomEmoji = strings.TrimSpace(status.CustomEmoji)
		if utf8.RuneCountInString(status.CustomText) > 128 || utf8.RuneCountInString(status.CustomEmoji) > 32 {
			return ErrSpaceInvalid
		}
		if status.CustomText == "" && status.CustomEmoji == "" {
			status.CustomExpiresAt = nil
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO user_status(user_id,chosen,custom_text,custom_emoji,custom_expires_at) VALUES($1,$2,NULLIF($3,''),NULLIF($4,''),$5)
			ON CONFLICT(user_id) DO UPDATE SET chosen=EXCLUDED.chosen,custom_text=EXCLUDED.custom_text,custom_emoji=EXCLUDED.custom_emoji,
			custom_expires_at=EXCLUDED.custom_expires_at,updated_at=now()`, userID, status.Chosen, status.CustomText, status.CustomEmoji, status.CustomExpiresAt)
		return err
	})
	if err != nil {
		return nil, err
	}
	live := status.live(time.Now())
	return &live, nil
}

func (db *Database) StatusAudience(ctx context.Context, userID string) ([]string, error) {
	out := []string{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT other FROM (
				SELECT b.user_id AS other FROM space_members a
				JOIN space_members b ON b.space_id=a.space_id AND b.user_id<>a.user_id
				JOIN spaces s ON s.id=a.space_id AND s.lifecycle_state='active'
				WHERE a.user_id=$1
			) people
			WHERE NOT EXISTS(SELECT 1 FROM user_blocks WHERE (blocker_id=$1 AND blocked_id=other) OR (blocker_id=other AND blocked_id=$1))`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

type AccountNotice struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

func (db *Database) AccountNotices(ctx context.Context, userID string) ([]AccountNotice, error) {
	out := []AccountNotice{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id,kind,payload,created_at FROM account_notices WHERE user_id=$1 AND seen_at IS NULL ORDER BY created_at`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var notice AccountNotice
			var raw []byte
			if err := rows.Scan(&notice.ID, &notice.Kind, &raw, &notice.CreatedAt); err != nil {
				return err
			}
			notice.Payload = json.RawMessage(raw)
			out = append(out, notice)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) MarkAccountNoticeSeen(ctx context.Context, userID, noticeID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE account_notices SET seen_at=now() WHERE id=$1 AND user_id=$2 AND seen_at IS NULL`, noticeID, userID)
		return err
	})
}

func (db *Database) CanJoinCall(ctx context.Context, userID, room string) (bool, error) {
	grant, err := db.CallGrant(ctx, userID, room)
	return grant.Join, err
}

func voiceRoomParts(room string) (spaceID, channelID string, ok bool) {
	rest, found := strings.CutPrefix(room, "space:")
	if !found {
		return "", "", false
	}
	spaceID, channelID, found = strings.Cut(rest, ":voice:")
	if !found || spaceID == "" || channelID == "" || strings.Contains(channelID, ":") {
		return "", "", false
	}
	return spaceID, channelID, true
}
