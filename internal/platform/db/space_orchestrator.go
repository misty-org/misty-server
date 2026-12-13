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

const (
	defaultOrchestratorName         = "Core"
	defaultOrchestratorInstructions = "You are Core, this Space's shared companion. Remember what teammates share, plan work clearly, delegate tasks to synced agent channels, and keep everyone in sync."
	defaultCoreAppearance           = `{"eyes":"sparkle","mouth":"smile","color":"blue","accessory":"headphones"}`
)

type SpaceOrchestrator struct {
	SpaceID        string          `json:"space_id"`
	ConversationID string          `json:"conversation_id"`
	AgentID        string          `json:"agent_id"`
	Name           string          `json:"name"`
	Instructions   string          `json:"instructions"`
	ContextText    string          `json:"context_text"`
	Appearance     json.RawMessage `json:"appearance"`
	Skills         []string        `json:"skills"`
	Enabled        bool            `json:"enabled"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type SpaceOrchestratorPatch struct {
	Name         *string          `json:"name"`
	Instructions *string          `json:"instructions"`
	ContextText  *string          `json:"context_text"`
	Appearance   *json.RawMessage `json:"appearance"`
	Skills       *[]string        `json:"skills"`
	Enabled      *bool            `json:"enabled"`
}

const spaceOrchestratorColumns = `space_id,conversation_id,agent_id,name,instructions,context_text,appearance,skills,enabled,created_at,updated_at`

func scanSpaceOrchestrator(row interface{ Scan(...any) error }, out *SpaceOrchestrator) error {
	var appearanceBytes, skillsBytes []byte
	if err := row.Scan(
		&out.SpaceID, &out.ConversationID, &out.AgentID, &out.Name, &out.Instructions,
		&out.ContextText, &appearanceBytes, &skillsBytes, &out.Enabled,
		&out.CreatedAt, &out.UpdatedAt,
	); err != nil {
		return err
	}
	if len(appearanceBytes) == 0 {
		out.Appearance = json.RawMessage(defaultCoreAppearance)
	} else {
		out.Appearance = json.RawMessage(appearanceBytes)
	}
	out.Skills = []string{}
	if len(skillsBytes) > 0 {
		_ = json.Unmarshal(skillsBytes, &out.Skills)
	}
	return nil
}

func (db *Database) GetOrInitSpaceOrchestrator(ctx context.Context, userID, spaceID string) (*SpaceOrchestrator, error) {
	out := &SpaceOrchestrator{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		err := scanSpaceOrchestrator(
			tx.QueryRowContext(ctx, `SELECT `+spaceOrchestratorColumns+` FROM space_orchestrators WHERE space_id=$1`, spaceID),
			out,
		)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return initSpaceOrchestratorTx(ctx, tx, userID, spaceID, out)
	})
	return out, err
}

func initSpaceOrchestratorTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, out *SpaceOrchestrator) error {
	agentID := "orchestrator_" + spaceID
	convID := "space_conversation_" + uuid.NewString()

	if _, err := tx.ExecContext(ctx, `INSERT INTO space_agents(
			space_id,agent_id,owner_user_id,agent_name,role,description,instructions,icon,avatar,
			engine_id,engine_model,reasoning_effort,origin,revision,updated_at,updated_by_user_id,
			skills,plugins,mcp_servers,connectors,project_id
		) VALUES($1,$2,$3,$4,'Space Core','Shared companion for this Space',$5,'','{}',
			'claude','','','orchestrator',1,NOW(),$3,'[]','[]','[]','[]',NULL)
		ON CONFLICT (space_id,agent_id) DO NOTHING`,
		spaceID, agentID, userID, defaultOrchestratorName, defaultOrchestratorInstructions,
	); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversations(
			id,space_id,title,created_by_user_id,visible_to_space,kind,agent_id,category_id,position,is_orchestrator
		) VALUES($1,$2,$3,$4,TRUE,$5,$6,NULL,0,TRUE)
		ON CONFLICT DO NOTHING`,
		convID, spaceID, defaultOrchestratorName, userID, ChannelKindAgent, agentID,
	); err != nil {
		return err
	}

	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM space_conversations WHERE space_id=$1 AND is_orchestrator=TRUE`, spaceID,
	).Scan(&convID); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
		SELECT $1,user_id FROM space_members WHERE space_id=$2
		ON CONFLICT DO NOTHING`, convID, spaceID); err != nil {
		return err
	}

	if err := createMainAgentThreadTx(ctx, tx, spaceID, convID, userID); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO space_orchestrators(
			space_id,conversation_id,agent_id,name,instructions
		) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT (space_id) DO NOTHING`,
		spaceID, convID, agentID, defaultOrchestratorName, defaultOrchestratorInstructions,
	); err != nil {
		return err
	}

	return scanSpaceOrchestrator(
		tx.QueryRowContext(ctx, `SELECT `+spaceOrchestratorColumns+` FROM space_orchestrators WHERE space_id=$1`, spaceID),
		out,
	)
}

func (db *Database) UpdateSpaceOrchestrator(ctx context.Context, userID, spaceID string, patch SpaceOrchestratorPatch) (*SpaceOrchestrator, error) {
	out := &SpaceOrchestrator{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		err := scanSpaceOrchestrator(
			tx.QueryRowContext(ctx, `SELECT `+spaceOrchestratorColumns+` FROM space_orchestrators WHERE space_id=$1 FOR UPDATE`, spaceID),
			out,
		)
		if errors.Is(err, sql.ErrNoRows) {
			if err := initSpaceOrchestratorTx(ctx, tx, userID, spaceID, out); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}

		if patch.Name != nil {
			name := strings.TrimSpace(*patch.Name)
			if name == "" || utf8.RuneCountInString(name) > maxSpaceAgentNameLength {
				return ErrSpaceInvalid
			}
			out.Name = name
		}
		if patch.Instructions != nil {
			inst := strings.TrimSpace(*patch.Instructions)
			if utf8.RuneCountInString(inst) > maxSpaceAgentInstructionsLength {
				return ErrSpaceInvalid
			}
			out.Instructions = inst
		}
		if patch.ContextText != nil {
			ctxText := strings.TrimSpace(*patch.ContextText)
			if utf8.RuneCountInString(ctxText) > maxSpaceAgentInstructionsLength {
				return ErrSpaceInvalid
			}
			out.ContextText = ctxText
		}
		if patch.Appearance != nil && len(*patch.Appearance) > 0 && len(*patch.Appearance) <= 4096 {
			if !json.Valid(*patch.Appearance) {
				return ErrSpaceInvalid
			}
			out.Appearance = *patch.Appearance
		}
		if patch.Skills != nil {
			cleaned := make([]string, 0, len(*patch.Skills))
			for _, sk := range *patch.Skills {
				if t := strings.TrimSpace(sk); t != "" && len(t) <= 64 {
					cleaned = append(cleaned, t)
				}
			}
			out.Skills = cleaned
		}
		if patch.Enabled != nil {
			out.Enabled = *patch.Enabled
		}

		skillsJSON, err := json.Marshal(out.Skills)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `UPDATE space_orchestrators
			SET name=$2,instructions=$3,context_text=$4,appearance=$5::jsonb,skills=$6::jsonb,
				enabled=$7,updated_at=NOW()
			WHERE space_id=$1
			RETURNING updated_at`,
			spaceID, out.Name, out.Instructions, out.ContextText, string(out.Appearance), string(skillsJSON),
			out.Enabled,
		).Scan(&out.UpdatedAt); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx,
			`UPDATE space_agents SET agent_name=$3,instructions=$4,updated_at=NOW(),updated_by_user_id=$5 WHERE space_id=$1 AND agent_id=$2`,
			spaceID, out.AgentID, out.Name, out.Instructions, userID,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE space_conversations SET title=$3,updated_at=NOW() WHERE id=$1 AND space_id=$2`,
			out.ConversationID, spaceID, out.Name,
		); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "orchestrator.updated", out.ConversationID, map[string]any{
			"space_id":        spaceID,
			"conversation_id": out.ConversationID,
			"name":            out.Name,
		})
		return err
	})
	return out, err
}

func (db *Database) ArchiveSpaceConversation(ctx context.Context, userID, spaceID, conversationID string, archived bool) (*SpaceConversation, error) {
	out := &SpaceConversation{ID: conversationID, SpaceID: spaceID, VisibleToSpace: true}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var isOrchestrator bool
		if err := tx.QueryRowContext(ctx,
			`SELECT title,COALESCE(created_by_user_id,''),kind,audience,is_orchestrator FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			conversationID, spaceID,
		).Scan(&out.Title, &out.CreatedByUserID, &out.Kind, &out.Audience, &isOrchestrator); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if isOrchestrator {
			return ErrSpaceForbidden
		}
		permissions, _, err := channelPermissionsForTx(ctx, tx, access, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) {
			return ErrSpaceNotFound
		}
		if !permissions.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		query := `UPDATE space_conversations SET archived_at=NOW(), updated_at=NOW() WHERE id=$1 AND space_id=$2`
		if !archived {
			query = `UPDATE space_conversations SET archived_at=NULL, updated_at=NOW() WHERE id=$1 AND space_id=$2`
		}
		if _, err := tx.ExecContext(ctx, query, conversationID, spaceID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID,
			map[string]any{"conversation_id": conversationID, "archived": archived, "viewer_user_id": privateViewer(out.Audience, userID)},
		); err != nil {
			return err
		}
		loaded, err := viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		if err == nil {
			out = loaded
		}
		return err
	})
	return out, err
}
