package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxOwnerDraftsPerUser    = 200
	MaxOwnerDraftBodyBytes   = 65536
	MaxOwnerDraftKeyLen      = 256
	MaxOwnerDraftMetaLen     = 256
	MaxOwnerDraftDeviceIDLen = 128
	maxDraftClockSkew        = 5 * time.Minute
)

// AccountTopicDrafts says that one of the owner's unsent drafts changed on another device.
// It never carries draft text, titles, or keys.
const AccountTopicDrafts = "drafts"

var ErrOwnerDraftInvalid = errors.New("invalid owner draft")

type OwnerDraft struct {
	DraftKey    string    `json:"draft_key"`
	TargetKind  string    `json:"target_kind"`
	TargetID    string    `json:"target_id"`
	Title       string    `json:"title"`
	FolderLabel string    `json:"folder_label"`
	Body        string    `json:"body"`
	UpdatedAt   time.Time `json:"updated_at"`
	DeviceID    string    `json:"device_id"`
}

type UpsertOwnerDraftInput struct {
	DraftKey    string
	TargetKind  string
	TargetID    string
	Title       string
	FolderLabel string
	Body        string
	UpdatedAt   *time.Time
	DeviceID    string
}

var ownerDraftSecretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`(?i)\bsk-[A-Za-z0-9_-]+`),
	regexp.MustCompile(`\b(?:gh[pousr]_|github_pat_|glpat-|xox[abprs]-)[A-Za-z0-9_-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`(?i)\bbearer\s+\S+`),
	regexp.MustCompile(`(?i)\b(?:api[_-]?key|access[_-]?token|refresh[_-]?token|client[_-]?secret|auth[_-]?token|token|password|passwd|secret)\s*[=:]\s*\S+`),
}

// RedactOwnerDraftSecrets masks obvious credentials and tokens before draft text is stored.
func RedactOwnerDraftSecrets(text string) string {
	out := strings.ReplaceAll(text, "\x00", "")
	for _, pattern := range ownerDraftSecretPatterns {
		out = pattern.ReplaceAllString(out, "***")
	}
	return out
}

func validOwnerDraftTargetKind(kind string) bool {
	switch kind {
	case "thread", "workspace", "bot", "shared", "page", "other":
		return true
	default:
		return false
	}
}

func clipRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var count int
	for idx := range s {
		if count == maxRunes {
			return s[:idx]
		}
		count++
	}
	return s
}

func sanitizeMeta(s string, maxRunes int) string {
	return clipRunes(strings.TrimSpace(strings.ReplaceAll(s, "\x00", "")), maxRunes)
}

func scanOwnerDraft(scanner interface{ Scan(...any) error }) (*OwnerDraft, error) {
	var d OwnerDraft
	if err := scanner.Scan(
		&d.DraftKey,
		&d.TargetKind,
		&d.TargetID,
		&d.Title,
		&d.FolderLabel,
		&d.Body,
		&d.UpdatedAt,
		&d.DeviceID,
	); err != nil {
		return nil, err
	}
	return &d, nil
}

func (db *Database) ListOwnerDrafts(ctx context.Context, userID string) ([]OwnerDraft, error) {
	out := []OwnerDraft{}
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT draft_key, target_kind, target_id, title, folder_label, body, updated_at, device_id
			FROM owner_drafts
			WHERE user_id = $1
			ORDER BY updated_at DESC, draft_key ASC
			LIMIT $2
		`, userID, MaxOwnerDraftsPerUser)
		if err != nil {
			return err
		}
		for rows.Next() {
			d, err := scanOwnerDraft(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			out = append(out, *d)
		}
		return cmp.Or(rows.Err(), rows.Close())
	})
	return out, err
}

func (db *Database) UpsertOwnerDraft(
	ctx context.Context,
	userID string,
	in UpsertOwnerDraftInput,
) (*OwnerDraft, error) {
	key := strings.TrimSpace(in.DraftKey)
	if key == "" || strings.ContainsRune(key, '\x00') || utf8.RuneCountInString(key) > MaxOwnerDraftKeyLen {
		return nil, ErrOwnerDraftInvalid
	}

	kind := strings.TrimSpace(in.TargetKind)
	if kind == "" {
		kind = "other"
	}
	if !validOwnerDraftTargetKind(kind) {
		return nil, ErrOwnerDraftInvalid
	}

	targetID := sanitizeMeta(in.TargetID, MaxOwnerDraftMetaLen)
	title := sanitizeMeta(in.Title, MaxOwnerDraftMetaLen)
	folderLabel := sanitizeMeta(in.FolderLabel, MaxOwnerDraftMetaLen)
	deviceID := sanitizeMeta(in.DeviceID, MaxOwnerDraftDeviceIDLen)

	body := RedactOwnerDraftSecrets(in.Body)
	if strings.TrimSpace(body) == "" || len(body) > MaxOwnerDraftBodyBytes {
		return nil, ErrOwnerDraftInvalid
	}

	now := time.Now().UTC()
	updatedAt := now
	if in.UpdatedAt != nil && !in.UpdatedAt.IsZero() {
		candidate := in.UpdatedAt.UTC()
		if candidate.After(now.Add(maxDraftClockSkew)) {
			updatedAt = now
		} else {
			updatedAt = candidate
		}
	}

	var out *OwnerDraft
	err := db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			INSERT INTO owner_drafts (
				user_id, draft_key, target_kind, target_id, title, folder_label, body, updated_at, device_id
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (user_id, draft_key) DO UPDATE
			SET target_kind = EXCLUDED.target_kind,
			    target_id = EXCLUDED.target_id,
			    title = EXCLUDED.title,
			    folder_label = EXCLUDED.folder_label,
			    body = EXCLUDED.body,
			    updated_at = EXCLUDED.updated_at,
			    device_id = EXCLUDED.device_id
			WHERE EXCLUDED.updated_at >= owner_drafts.updated_at
			RETURNING draft_key, target_kind, target_id, title, folder_label, body, updated_at, device_id
		`, userID, key, kind, targetID, title, folderLabel, body, updatedAt, deviceID)

		draft, scanErr := scanOwnerDraft(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			// A newer write from another device already won; return that row untouched.
			existing, curErr := scanOwnerDraft(tx.QueryRowContext(ctx, `
				SELECT draft_key, target_kind, target_id, title, folder_label, body, updated_at, device_id
				FROM owner_drafts
				WHERE user_id = $1 AND draft_key = $2
			`, userID, key))
			if curErr != nil {
				return curErr
			}
			out = existing
			return nil
		}
		if scanErr != nil {
			return scanErr
		}
		out = draft

		// Keep each account bounded to MaxOwnerDraftsPerUser newest drafts.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM owner_drafts
			WHERE user_id = $1
			  AND draft_key IN (
			      SELECT draft_key
			      FROM owner_drafts
			      WHERE user_id = $1
			      ORDER BY updated_at DESC, draft_key ASC
			      OFFSET $2
			  )
		`, userID, MaxOwnerDraftsPerUser); err != nil {
			return err
		}

		return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicDrafts})
	})
	return out, err
}

func (db *Database) DeleteOwnerDraft(ctx context.Context, userID, draftKey string) error {
	key := strings.TrimSpace(draftKey)
	if key == "" || strings.ContainsRune(key, '\x00') || utf8.RuneCountInString(key) > MaxOwnerDraftKeyLen {
		return ErrOwnerDraftInvalid
	}
	return db.WithRLSContext(ctx, userRLSSettings(userID), func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			DELETE FROM owner_drafts
			WHERE user_id = $1 AND draft_key = $2
		`, userID, key)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected > 0 {
			return notifyAccountEventTx(ctx, tx, AccountEvent{UserID: userID, Topic: AccountTopicDrafts})
		}
		return nil
	})
}
