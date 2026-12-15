package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

const (
	mainChannelName     = "main"
	mainChannelEngineID = "claude"
	mainChannelOrigin   = "orchestrator"
)

func ensureMainChannelTx(ctx context.Context, tx *sql.Tx, spaceID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:main-channel:"+spaceID); err != nil {
		return err
	}
	var ownerID string
	if err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM spaces WHERE id=$1`, spaceID).Scan(&ownerID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_orchestrators(space_id,conversation_id,agent_id,name,instructions,enabled,voice_id)
		VALUES($1,NULL,'',$2,$3,TRUE,'') ON CONFLICT (space_id) DO NOTHING`,
		spaceID, mainChannelName, defaultOrchestratorInstructions); err != nil {
		return err
	}
	var channelID, agentID string
	err := tx.QueryRowContext(ctx, `SELECT id,COALESCE(agent_id,'') FROM space_conversations WHERE space_id=$1 AND is_orchestrator`,
		spaceID).Scan(&channelID, &agentID)
	switch {
	case err == nil:
		return adoptMainChannelTx(ctx, tx, spaceID, ownerID, channelID, agentID)
	case errors.Is(err, sql.ErrNoRows):
		return createMainChannelTx(ctx, tx, spaceID, ownerID)
	}
	return err
}

func adoptMainChannelTx(ctx context.Context, tx *sql.Tx, spaceID, ownerID, channelID, agentID string) error {
	renamed, err := tx.ExecContext(ctx, `UPDATE space_orchestrators SET name=$2,enabled=TRUE,conversation_id=$3,agent_id=$4,updated_at=NOW()
		WHERE space_id=$1 AND name IN ('Core','Orchestrator')`, spaceID, mainChannelName, channelID, agentID)
	if err != nil {
		return err
	}
	if changed, err := renamed.RowsAffected(); err != nil || changed == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET title=$2,updated_at=NOW() WHERE id=$1`, channelID, mainChannelName); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_agents SET agent_name=$3,revision=revision+1,updated_at=NOW()
		WHERE space_id=$1 AND agent_id=$2`, spaceID, agentID, mainChannelName); err != nil {
		return err
	}
	return recordConversationUpdatedTx(ctx, tx, spaceID, ownerID, channelID)
}

func createMainChannelTx(ctx context.Context, tx *sql.Tx, spaceID, ownerID string) error {
	agentID := "main-" + uuid.NewString()
	channelID := "space_conversation_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_agents(space_id,agent_id,owner_user_id,agent_name,instructions,engine_id,visibility,revision,updated_by_user_id,origin)
		VALUES($1,$2,$3,$4,$5,$6,'public',1,$3,$7)`,
		spaceID, agentID, ownerID, mainChannelName, defaultOrchestratorInstructions, mainChannelEngineID, mainChannelOrigin); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversations(id,space_id,title,created_by_user_id,visible_to_space,audience,kind,agent_id,is_orchestrator)
		VALUES($1,$2,$3,$4,TRUE,'space','agent',$5,TRUE)`, channelID, spaceID, mainChannelName, ownerID, agentID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
		SELECT $1,user_id FROM space_members WHERE space_id=$2 ON CONFLICT DO NOTHING`, channelID, spaceID); err != nil {
		return err
	}
	if err := createMainAgentThreadTx(ctx, tx, spaceID, channelID, ownerID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_orchestrators SET conversation_id=$2,agent_id=$3,name=$4,enabled=TRUE,updated_at=NOW()
		WHERE space_id=$1`, spaceID, channelID, agentID, mainChannelName); err != nil {
		return err
	}
	_, err := recordSpaceEventTx(ctx, tx, spaceID, ownerID, "conversation.created", channelID, map[string]any{
		"conversation_id": channelID, "title": mainChannelName, "kind": ChannelKindAgent,
		"audience": ChannelAudienceSpace, "agent_id": agentID,
	})
	return err
}

func mainChannelTx(ctx context.Context, tx *sql.Tx, conversationID string) (bool, error) {
	var main bool
	err := tx.QueryRowContext(ctx, `SELECT is_orchestrator FROM space_conversations WHERE id=$1`, conversationID).Scan(&main)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return main, err
}

func mainAgentTx(ctx context.Context, tx *sql.Tx, spaceID, agentID string) (bool, error) {
	var main bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversations
		WHERE space_id=$1 AND agent_id=$2 AND is_orchestrator)`, spaceID, agentID).Scan(&main)
	return main, err
}
