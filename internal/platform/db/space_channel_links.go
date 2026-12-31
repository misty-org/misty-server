package db

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

type SpaceChannelLink struct {
	ID              string    `json:"id"`
	SpaceID         string    `json:"space_id"`
	ConversationID  string    `json:"conversation_id,omitempty"`
	Kind            string    `json:"kind"`
	Label           string    `json:"label"`
	URL             string    `json:"url,omitempty"`
	TargetID        string    `json:"target_id,omitempty"`
	Position        int       `json:"position"`
	Accessible      bool      `json:"accessible"`
	CreatedByUserID string    `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

func normalizeChannelLinkURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 {
		return "", ErrSpaceInvalid
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", ErrSpaceInvalid
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Host == "" || parsed.User != nil {
			return "", ErrSpaceInvalid
		}
	case "mailto":
		if parsed.Opaque == "" && parsed.Path == "" {
			return "", ErrSpaceInvalid
		}
	default:
		return "", ErrSpaceInvalid
	}
	return trimmed, nil
}

func (db *Database) SpaceChannelLinks(ctx context.Context, userID, spaceID, conversationID string) ([]SpaceChannelLink, error) {
	items := []SpaceChannelLink{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesRead); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,COALESCE(conversation_id,''),kind,label,url,target_id,position,COALESCE(created_by_user_id,''),created_at
			FROM space_channel_links
			WHERE space_id=$1 AND COALESCE(conversation_id,'')=$2
			ORDER BY position ASC, created_at ASC`, spaceID, conversationID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceChannelLink
			if err := rows.Scan(&item.ID, &item.SpaceID, &item.ConversationID, &item.Kind, &item.Label, &item.URL, &item.TargetID, &item.Position, &item.CreatedByUserID, &item.CreatedAt); err != nil {
				rows.Close()
				return err
			}
			item.Accessible = true
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		// Enforce Library page privacy: a viewer who cannot open a linked artifact sees only that it is private.
		for index := range items {
			if items[index].Kind == "artifact" && items[index].TargetID != "" {
				var sees bool
				if err := tx.QueryRowContext(ctx, `SELECT misty_sees_artifact($1,$2)`, items[index].TargetID, userID).Scan(&sees); err != nil {
					return err
				}
				if !sees {
					items[index].Accessible = false
					items[index].Label = "Private page"
					items[index].TargetID = ""
					items[index].URL = ""
				}
			}
		}
		return nil
	})
	return items, err
}

func (db *Database) CreateSpaceChannelLink(ctx context.Context, userID, spaceID, conversationID, kind, label, rawURL, targetID string) (*SpaceChannelLink, error) {
	kind = strings.TrimSpace(kind)
	label = strings.TrimSpace(label)
	targetID = strings.TrimSpace(targetID)
	if label == "" || utf8.RuneCountInString(label) > 120 || !wordfilter.Allows(label) {
		return nil, ErrSpaceInvalid
	}
	cleanURL := ""
	switch kind {
	case "url":
		var err error
		cleanURL, err = normalizeChannelLinkURL(rawURL)
		if err != nil {
			return nil, err
		}
	case "artifact", "file", "task":
		if targetID == "" {
			return nil, ErrSpaceInvalid
		}
	default:
		return nil, ErrSpaceInvalid
	}
	out := &SpaceChannelLink{
		ID:              "clink_" + uuid.NewString(),
		SpaceID:         spaceID,
		ConversationID:  conversationID,
		Kind:            kind,
		Label:           label,
		URL:             cleanURL,
		TargetID:        targetID,
		Accessible:      true,
		CreatedByUserID: userID,
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		if kind == "artifact" {
			var ok bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_artifacts WHERE id=$1 AND space_id=$2 AND deleted_at IS NULL) AND misty_sees_artifact($1,$3)`,
				targetID, spaceID, userID).Scan(&ok); err != nil || !ok {
				return ErrSpaceForbidden
			}
		} else if kind == "task" {
			var ok bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_tasks WHERE id=$1 AND space_id=$2 AND deleted_at IS NULL)`,
				targetID, spaceID).Scan(&ok); err != nil || !ok {
				return ErrSpaceNotFound
			}
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_channel_links(id,space_id,conversation_id,kind,label,url,target_id,position,created_by_user_id)
			VALUES($1,$2,NULLIF($3,''),$4,$5,$6,$7,(SELECT COALESCE(MAX(position)+1,0) FROM space_channel_links WHERE space_id=$2 AND COALESCE(conversation_id,'')=$3),$8)
			RETURNING position,created_at`,
			out.ID, spaceID, conversationID, kind, label, cleanURL, targetID, userID).Scan(&out.Position, &out.CreatedAt); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.links_updated", conversationID, map[string]any{
			"conversation_id": conversationID,
		})
		return err
	})
	return out, err
}

func (db *Database) ReorderSpaceChannelLinks(ctx context.Context, userID, spaceID, conversationID string, ids []string) error {
	ids = uniqueSpaceIDs(ids)
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		for pos, id := range ids {
			if _, err := tx.ExecContext(ctx, `UPDATE space_channel_links SET position=$1 WHERE id=$2 AND space_id=$3 AND COALESCE(conversation_id,'')=$4`,
				pos, id, spaceID, conversationID); err != nil {
				return err
			}
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.links_updated", conversationID, map[string]any{
			"conversation_id": conversationID,
		})
		return err
	})
}

func (db *Database) DeleteSpaceChannelLink(ctx context.Context, userID, spaceID, linkID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var conversationID string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(conversation_id,'') FROM space_channel_links WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			linkID, spaceID).Scan(&conversationID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := requireSpaceChannelWriteTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_channel_links WHERE id=$1`, linkID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.links_updated", conversationID, map[string]any{
			"conversation_id": conversationID,
		})
		return err
	})
}
