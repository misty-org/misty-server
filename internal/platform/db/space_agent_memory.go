package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"time"
	"unicode/utf8"
)

const (
	AgentMemoryIndexName = "MEMORY.md"
	MaxAgentMemoryBytes  = 256 << 10
)

var agentMemoryNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}\.md$`)

func ValidAgentMemoryName(name string) bool {
	return name == AgentMemoryIndexName || agentMemoryNamePattern.MatchString(name)
}

type AgentMemoryFile struct {
	Name      string    `json:"name"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
}

func requireAgentMemoryTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string) error {
	if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
		return err
	}
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT visibility='public' OR owner_user_id=$3 FROM space_agents WHERE space_id=$1 AND agent_id=$2`,
		spaceID, agentID, userID).Scan(&visible)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !visible) {
		return ErrSpaceNotFound
	}
	return err
}

func (db *Database) AgentMemory(ctx context.Context, userID, spaceID, agentID string) ([]AgentMemoryFile, error) {
	files := []AgentMemoryFile{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAgentMemoryTx(ctx, tx, userID, spaceID, agentID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT name,content,updated_at,updated_by FROM space_agent_memory
			WHERE space_id=$1 AND agent_id=$2 ORDER BY name<>$3,name`, spaceID, agentID, AgentMemoryIndexName)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var file AgentMemoryFile
			if err := rows.Scan(&file.Name, &file.Content, &file.UpdatedAt, &file.UpdatedBy); err != nil {
				return err
			}
			files = append(files, file)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func (db *Database) PutAgentMemory(ctx context.Context, userID, spaceID, agentID, name, content string) (*AgentMemoryFile, error) {
	if !ValidAgentMemoryName(name) || len(content) > MaxAgentMemoryBytes || !utf8.ValidString(content) {
		return nil, ErrSpaceInvalid
	}
	out := &AgentMemoryFile{Name: name, Content: content, UpdatedBy: userID}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAgentMemoryTx(ctx, tx, userID, spaceID, agentID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `INSERT INTO space_agent_memory(space_id,agent_id,name,content,updated_by)
			VALUES($1,$2,$3,$4,$5)
			ON CONFLICT (space_id,agent_id,name) DO UPDATE SET content=EXCLUDED.content,updated_by=EXCLUDED.updated_by,updated_at=NOW()
			RETURNING updated_at`, spaceID, agentID, name, content, userID).Scan(&out.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteAgentMemory(ctx context.Context, userID, spaceID, agentID, name string) error {
	if !ValidAgentMemoryName(name) {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAgentMemoryTx(ctx, tx, userID, spaceID, agentID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM space_agent_memory WHERE space_id=$1 AND agent_id=$2 AND name=$3`, spaceID, agentID, name)
		return err
	})
}
