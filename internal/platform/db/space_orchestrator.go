package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/misty-org/misty-server/internal/spaces"
)

const (
	defaultOrchestratorName         = "Core"
	defaultOrchestratorInstructions = "You are Core, this Space's shared companion. Remember what teammates share, plan work clearly, delegate tasks to synced agent channels, and keep everyone in sync."
	defaultCoreAppearance           = `{"eyes":"sparkle","mouth":"smile","color":"blue","accessory":"headphones"}`
)

type SpaceOrchestrator struct {
	SpaceID        string          `json:"space_id"`
	ConversationID string          `json:"conversation_id,omitempty"`
	AgentID        string          `json:"agent_id,omitempty"`
	Name           string          `json:"name"`
	Instructions   string          `json:"instructions"`
	ContextText    string          `json:"context_text"`
	VoiceID        string          `json:"voice_id"`
	VoiceKeySaved  bool            `json:"voice_key_saved"`
	VoiceTurns     int             `json:"voice_turns_per_day"`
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
	VoiceID      *string          `json:"voice_id"`
	Appearance   *json.RawMessage `json:"appearance"`
	Skills       *[]string        `json:"skills"`
	Enabled      *bool            `json:"enabled"`
	ChannelID    *string          `json:"conversation_id"`
	AgentID      *string          `json:"agent_id"`
	VoiceTurns   *int             `json:"voice_turns_per_day"`
}

const spaceOrchestratorColumns = `space_id,COALESCE(conversation_id,''),COALESCE(agent_id,''),name,instructions,context_text,COALESCE(voice_id,''),appearance,skills,enabled,created_at,updated_at,voice_key_sealed IS NOT NULL,voice_turns_per_day`

func scanSpaceOrchestrator(row interface{ Scan(...any) error }, out *SpaceOrchestrator) error {
	var appearanceBytes, skillsBytes []byte
	if err := row.Scan(
		&out.SpaceID, &out.ConversationID, &out.AgentID, &out.Name, &out.Instructions,
		&out.ContextText, &out.VoiceID, &appearanceBytes, &skillsBytes, &out.Enabled,
		&out.CreatedAt, &out.UpdatedAt, &out.VoiceKeySaved, &out.VoiceTurns,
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_orchestrators(
			space_id,conversation_id,agent_id,name,instructions,enabled,voice_id
		) VALUES($1,NULL,'',$2,$3,FALSE,'')
		ON CONFLICT (space_id) DO NOTHING`,
		spaceID, defaultOrchestratorName, defaultOrchestratorInstructions,
	); err != nil {
		return err
	}

	return scanSpaceOrchestrator(
		tx.QueryRowContext(ctx, `SELECT `+spaceOrchestratorColumns+` FROM space_orchestrators WHERE space_id=$1`, spaceID),
		out,
	)
}

func (db *Database) UpdateSpaceOrchestrator(ctx context.Context, userID, spaceID string, patch SpaceOrchestratorPatch) (*SpaceOrchestrator, error) {
	if patch.VoiceTurns != nil {
		if *patch.VoiceTurns < 0 || *patch.VoiceTurns > 1000 {
			return nil, ErrSpaceInvalid
		}
		if err := db.RequireSpacePermission(ctx, userID, spaceID, spaces.PermissionAdministrator); err != nil {
			return nil, err
		}
	}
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
		if patch.VoiceID != nil {
			v := strings.TrimSpace(*patch.VoiceID)
			if len(v) > 128 {
				return ErrSpaceInvalid
			}
			out.VoiceID = v
		}
		if patch.Enabled != nil {
			out.Enabled = *patch.Enabled
		}

		if patch.ChannelID != nil && patch.AgentID != nil {
			if err := bindOrchestratorChannelTx(ctx, tx, userID, spaceID, *patch.ChannelID, *patch.AgentID, out); err != nil {
				return err
			}
		}

		if patch.VoiceTurns != nil {
			out.VoiceTurns = *patch.VoiceTurns
		}

		skillsJSON, err := json.Marshal(out.Skills)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `UPDATE space_orchestrators
			SET name=$2,instructions=$3,context_text=$4,voice_id=$5,appearance=$6::jsonb,skills=$7::jsonb,
				enabled=$8,conversation_id=NULLIF($9,''),agent_id=$10,voice_turns_per_day=$11,updated_at=NOW()
			WHERE space_id=$1
			RETURNING updated_at`,
			spaceID, out.Name, out.Instructions, out.ContextText, out.VoiceID, string(out.Appearance), string(skillsJSON),
			out.Enabled, out.ConversationID, out.AgentID, out.VoiceTurns,
		).Scan(&out.UpdatedAt); err != nil {
			return err
		}

		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "orchestrator.updated", spaceID, map[string]any{
			"space_id": spaceID,
			"name":     out.Name,
			"enabled":  out.Enabled,
			"voice_id": out.VoiceID,
		})
		return err
	})
	return out, err
}

func bindOrchestratorChannelTx(ctx context.Context, tx *sql.Tx, userID, spaceID, channelID, agentID string, out *SpaceOrchestrator) error {
	if out.ConversationID != "" && out.ConversationID != channelID {
		var live bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversations
			WHERE id=$1 AND space_id=$2 AND archived_at IS NULL)`, out.ConversationID, spaceID).Scan(&live); err != nil {
			return err
		}
		if live {
			return ErrSpaceConflict
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE space_conversations SET is_orchestrator=TRUE
		WHERE id=$1 AND space_id=$2 AND agent_id=$3 AND kind='agent' AND audience='space' AND created_by_user_id=$4`,
		channelID, spaceID, agentID, userID)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 0 {
		if err == nil {
			err = ErrSpaceInvalid
		}
		return err
	}
	out.ConversationID, out.AgentID = channelID, agentID
	return nil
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
