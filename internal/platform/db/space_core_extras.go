package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type SpaceCoreMemory struct {
	ID              string    `json:"id"`
	SpaceID         string    `json:"space_id"`
	Title           string    `json:"title"`
	Content         string    `json:"content"`
	Category        string    `json:"category"`
	CreatedByUserID string    `json:"created_by_user_id"`
	CreatedByName   string    `json:"created_by_name"`
	CreatedAt       time.Time `json:"created_at"`
}

type SpaceCoreMessage struct {
	ID           string          `json:"id"`
	SpaceID      string          `json:"space_id"`
	Role         string          `json:"role"`
	SenderUserID *string         `json:"sender_user_id,omitempty"`
	SenderName   string          `json:"sender_name,omitempty"`
	RunByUserID  *string         `json:"run_by_user_id,omitempty"`
	RunByName    string          `json:"run_by_name,omitempty"`
	Content      string          `json:"content"`
	Meta         json.RawMessage `json:"meta,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
}

func (db *Database) ListSpaceCoreMemories(ctx context.Context, userID, spaceID string) ([]SpaceCoreMemory, error) {
	items := []SpaceCoreMemory{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT m.id,m.space_id,m.title,m.content,m.category,m.created_by_user_id,COALESCE(u.username,''),m.created_at
			FROM space_core_memories m LEFT JOIN users u ON u.id=m.created_by_user_id
			WHERE m.space_id=$1 ORDER BY m.created_at DESC LIMIT 200`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceCoreMemory
			if err := rows.Scan(&item.ID, &item.SpaceID, &item.Title, &item.Content, &item.Category, &item.CreatedByUserID, &item.CreatedByName, &item.CreatedAt); err != nil {
				return err
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}

func (db *Database) CreateSpaceCoreMemory(ctx context.Context, userID, spaceID, title, content, category string) (*SpaceCoreMemory, error) {
	title = strings.TrimSpace(title)
	content = strings.TrimSpace(content)
	category = strings.TrimSpace(category)
	if title == "" || content == "" || utf8.RuneCountInString(title) > 120 || utf8.RuneCountInString(content) > 4000 {
		return nil, ErrSpaceInvalid
	}
	if category == "" {
		category = "general"
	}
	out := &SpaceCoreMemory{
		ID: "core_mem_" + uuid.NewString(), SpaceID: spaceID,
		Title: title, Content: content, Category: category, CreatedByUserID: userID,
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireMainWriteTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_core_memories(id,space_id,title,content,category,created_by_user_id)
			VALUES($1,$2,$3,$4,$5,$6) RETURNING created_at`,
			out.ID, spaceID, title, content, category, userID,
		).Scan(&out.CreatedAt); err != nil {
			return err
		}
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(&out.CreatedByName)
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "core.memory.created", out.ID, map[string]any{"memory_id": out.ID})
		return err
	})
	return out, err
}

func requireMainWriteTx(ctx context.Context, tx *sql.Tx, userID, spaceID string) error {
	if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
		return err
	}
	if err := ensureMainChannelTx(ctx, tx, spaceID); err != nil {
		return err
	}
	var channelID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM space_conversations WHERE space_id=$1 AND is_orchestrator`, spaceID).Scan(&channelID); err != nil {
		return err
	}
	channel, err := agentChannelTx(ctx, tx, userID, spaceID, channelID)
	if err != nil {
		return err
	}
	if !channel.canSend {
		return ErrSpaceForbidden
	}
	return nil
}

func (db *Database) DeleteSpaceCoreMemory(ctx context.Context, userID, spaceID, memoryID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var creatorID string
		err = tx.QueryRowContext(ctx, `SELECT created_by_user_id FROM space_core_memories WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			memoryID, spaceID).Scan(&creatorID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if creatorID != userID {
			var agentID string
			err = tx.QueryRowContext(ctx, `SELECT agent_id FROM space_orchestrators WHERE space_id=$1`, spaceID).Scan(&agentID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			canEdit, err := canEditMainAgentTx(ctx, tx, access, spaceID, agentID, userID)
			if err != nil {
				return err
			}
			if !canEdit {
				return ErrSpaceForbidden
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_core_memories WHERE id=$1 AND space_id=$2`, memoryID, spaceID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "core.memory.deleted", memoryID, map[string]any{"memory_id": memoryID})
		return err
	})
}

func (db *Database) ListSpaceCoreMessages(ctx context.Context, userID, spaceID string, limit int) ([]SpaceCoreMessage, error) {
	if limit < 1 || limit > 200 {
		limit = 80
	}
	items := []SpaceCoreMessage{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,role,sender_user_id,sender_name,run_by_user_id,run_by_name,content,meta,created_at FROM (
			SELECT m.id,m.space_id,m.role,m.sender_user_id,COALESCE(u.username,'') AS sender_name,
				m.run_by_user_id,COALESCE(r.username,'') AS run_by_name,m.content,m.meta,m.created_at
			FROM space_core_messages m LEFT JOIN users u ON u.id=m.sender_user_id LEFT JOIN users r ON r.id=m.run_by_user_id
			WHERE m.space_id=$1 ORDER BY m.created_at DESC LIMIT $2
		) recent ORDER BY created_at ASC`, spaceID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceCoreMessage
			var metaBytes []byte
			if err := rows.Scan(&item.ID, &item.SpaceID, &item.Role, &item.SenderUserID, &item.SenderName, &item.RunByUserID, &item.RunByName, &item.Content, &metaBytes, &item.CreatedAt); err != nil {
				return err
			}
			if len(metaBytes) > 0 {
				item.Meta = json.RawMessage(metaBytes)
			}
			items = append(items, item)
		}
		return rows.Err()
	})
	return items, err
}

func (db *Database) CreateSpaceCoreMessage(ctx context.Context, userID, spaceID, role, content string, meta ...json.RawMessage) (*SpaceCoreMessage, error) {
	content = strings.TrimSpace(content)
	if content == "" || utf8.RuneCountInString(content) > 16000 || (role != "user" && role != "assistant") {
		return nil, ErrSpaceInvalid
	}
	var metaArg any
	var metaRaw json.RawMessage
	if len(meta) > 0 && len(meta[0]) > 0 {
		if len(meta[0]) > 64<<10 || !json.Valid(meta[0]) {
			return nil, ErrSpaceInvalid
		}
		metaRaw = meta[0]
		metaArg = string(meta[0])
	}
	out := &SpaceCoreMessage{
		ID: "core_msg_" + uuid.NewString(), SpaceID: spaceID, Role: role, Content: content, Meta: metaRaw,
	}
	var senderArg, runByArg any
	if role == "user" {
		out.SenderUserID = &userID
		senderArg = userID
	} else {
		out.RunByUserID = &userID
		runByArg = userID
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_core_messages(id,space_id,role,sender_user_id,run_by_user_id,content,meta)
			VALUES($1,$2,$3,$4,$5,$6,$7::jsonb) RETURNING created_at`,
			out.ID, spaceID, role, senderArg, runByArg, content, metaArg,
		).Scan(&out.CreatedAt); err != nil {
			return err
		}
		name := &out.SenderName
		if role != "user" {
			name = &out.RunByName
		}
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(username,'') FROM users WHERE id=$1`, userID).Scan(name)
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "core.message.created", out.ID, map[string]any{"message_id": out.ID, "role": role})
		return err
	})
	return out, err
}
