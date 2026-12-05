package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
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
	Person     string    `json:"person"`
	PersonName string    `json:"person_name"`
	Name       string    `json:"name"`
	Content    string    `json:"content"`
	Version    int64     `json:"version"`
	UpdatedAt  time.Time `json:"updated_at"`
	UpdatedBy  string    `json:"updated_by"`
}

type AgentMemoryScope struct {
	SpaceID        string
	AgentID        string
	ConversationID string
}

func requireAgentMemoryTx(ctx context.Context, tx *sql.Tx, userID string, scope AgentMemoryScope) error {
	if scope.ConversationID != "" {
		if err := requireSpaceConversationMemberTx(ctx, tx, userID, scope.SpaceID, scope.ConversationID); err != nil {
			return err
		}
		var listed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversation_agents WHERE conversation_id=$1 AND agent_id=$2)`,
			scope.ConversationID, scope.AgentID).Scan(&listed); err != nil {
			return err
		}
		if !listed {
			return ErrSpaceNotFound
		}
		return nil
	}
	if _, err := requireSpaceMemberTx(ctx, tx, scope.SpaceID, userID); err != nil {
		return err
	}
	var visible bool
	err := tx.QueryRowContext(ctx, `SELECT visibility='public' OR owner_user_id=$3 FROM space_agents WHERE space_id=$1 AND agent_id=$2`,
		scope.SpaceID, scope.AgentID, userID).Scan(&visible)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !visible) {
		return ErrSpaceNotFound
	}
	return err
}

func requireMemoryPersonTx(ctx context.Context, tx *sql.Tx, scope AgentMemoryScope, person string) error {
	var known bool
	query := `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`
	args := []any{scope.SpaceID, person}
	if scope.ConversationID != "" {
		query = `SELECT EXISTS(SELECT 1 FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2)`
		args = []any{scope.ConversationID, person}
	}
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&known); err != nil {
		return err
	}
	if !known {
		return ErrSpaceInvalid
	}
	return nil
}

func (db *Database) AgentMemory(ctx context.Context, userID string, scope AgentMemoryScope) ([]AgentMemoryFile, error) {
	files := []AgentMemoryFile{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAgentMemoryTx(ctx, tx, userID, scope); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT m.person_user_id,COALESCE(u.username,''),m.name,m.content,m.version,m.updated_at,m.updated_by
			FROM space_agent_memory m LEFT JOIN users u ON u.id=m.person_user_id
			WHERE m.space_id=$1 AND m.agent_id=$2 AND m.conversation_id=$3
			ORDER BY m.person_user_id<>$4,u.username,m.person_user_id,m.name<>$5,m.name`,
			scope.SpaceID, scope.AgentID, scope.ConversationID, userID, AgentMemoryIndexName)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var file AgentMemoryFile
			if err := rows.Scan(&file.Person, &file.PersonName, &file.Name, &file.Content, &file.Version, &file.UpdatedAt, &file.UpdatedBy); err != nil {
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

func (db *Database) PutAgentMemory(ctx context.Context, userID string, scope AgentMemoryScope, person, name, content string, baseVersion int64) (*AgentMemoryFile, error) {
	person = strings.TrimSpace(person)
	if person == "" {
		person = userID
	}
	if !ValidAgentMemoryName(name) || len(content) > MaxAgentMemoryBytes || !utf8.ValidString(content) || baseVersion < 0 {
		return nil, ErrSpaceInvalid
	}
	out := &AgentMemoryFile{Person: person, Name: name, Content: content, UpdatedBy: userID}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAgentMemoryTx(ctx, tx, userID, scope); err != nil {
			return err
		}
		if err := requireMemoryPersonTx(ctx, tx, scope, person); err != nil {
			return err
		}
		var current int64
		err := tx.QueryRowContext(ctx, `SELECT version FROM space_agent_memory
			WHERE space_id=$1 AND agent_id=$2 AND conversation_id=$3 AND person_user_id=$4 AND name=$5 FOR UPDATE`,
			scope.SpaceID, scope.AgentID, scope.ConversationID, person, name).Scan(&current)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if baseVersion != 0 {
				return ErrSpaceConflict
			}
			out.Version = 1
			return tx.QueryRowContext(ctx, `INSERT INTO space_agent_memory(space_id,agent_id,conversation_id,person_user_id,name,content,updated_by,version)
				VALUES($1,$2,$3,$4,$5,$6,$7,1) RETURNING updated_at`,
				scope.SpaceID, scope.AgentID, scope.ConversationID, person, name, content, userID).Scan(&out.UpdatedAt)
		case err != nil:
			return err
		}
		if baseVersion != current {
			return ErrSpaceConflict
		}
		out.Version = current + 1
		return tx.QueryRowContext(ctx, `UPDATE space_agent_memory SET content=$6,updated_by=$7,version=version+1,updated_at=NOW()
			WHERE space_id=$1 AND agent_id=$2 AND conversation_id=$3 AND person_user_id=$4 AND name=$5 RETURNING updated_at`,
			scope.SpaceID, scope.AgentID, scope.ConversationID, person, name, content, userID).Scan(&out.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteAgentMemory(ctx context.Context, userID string, scope AgentMemoryScope, person, name string) error {
	person = strings.TrimSpace(person)
	if person == "" {
		person = userID
	}
	if !ValidAgentMemoryName(name) || name == AgentMemoryIndexName {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireAgentMemoryTx(ctx, tx, userID, scope); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM space_agent_memory
			WHERE space_id=$1 AND agent_id=$2 AND conversation_id=$3 AND person_user_id=$4 AND name=$5`,
			scope.SpaceID, scope.AgentID, scope.ConversationID, person, name)
		return err
	})
}
