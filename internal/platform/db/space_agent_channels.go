package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/misty-org/misty-server/internal/spaces"
)

const (
	ChannelKindText  = "text"
	ChannelKindVoice = "voice"
	ChannelKindAgent = "agent"
)

func isChannelKind(kind string) bool {
	return kind == ChannelKindText || kind == ChannelKindVoice || kind == ChannelKindAgent
}

func NormalizeChannelKind(kind string) (string, error) {
	kind = strings.TrimSpace(kind)
	if kind == "" {
		return ChannelKindText, nil
	}
	if !isChannelKind(kind) {
		return "", ErrSpaceInvalid
	}
	return kind, nil
}

func agentChannelReaderTx(ctx context.Context, tx *sql.Tx, userID, conversationID string) (bool, error) {
	var reader bool
	err := tx.QueryRowContext(ctx, `SELECT c.kind<>'agent' OR EXISTS(SELECT 1 FROM space_agents a
		JOIN project_members pm ON pm.project_id=a.project_id AND pm.user_id=$2
		JOIN space_projects p ON p.id=a.project_id AND p.archived_at IS NULL
		WHERE a.space_id=c.space_id AND a.agent_id=c.agent_id)
		FROM space_conversations c WHERE c.id=$1`, conversationID, userID).Scan(&reader)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return reader, err
}

func agentChannelMessagePermissionsTx(ctx context.Context, tx *sql.Tx, userID, conversationID, kind string, permissions spaces.PermissionSet) (spaces.PermissionSet, error) {
	if kind != ChannelKindAgent {
		return permissions, nil
	}
	reader, err := agentChannelReaderTx(ctx, tx, userID, conversationID)
	if err != nil {
		return nil, err
	}
	if !reader {
		return nil, ErrSpaceNotFound
	}
	if !permissions.Has(PermissionMessagesRead) {
		return spaces.PermissionSet{}, nil
	}
	return spaces.PermissionSet{PermissionMessagesRead: true}, nil
}

func requireAgentChannelAgentTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string) error {
	if agentID == "" {
		return ErrSpaceInvalid
	}
	visible, err := agentVisibleTx(ctx, tx, userID, spaceID, agentID)
	if err != nil {
		return err
	}
	if !visible {
		return ErrSpaceForbidden
	}
	var archived bool
	if err := tx.QueryRowContext(ctx, `SELECT p.archived_at IS NOT NULL FROM space_agents a
		JOIN space_projects p ON p.id=a.project_id WHERE a.space_id=$1 AND a.agent_id=$2`, spaceID, agentID).Scan(&archived); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceForbidden
		}
		return err
	}
	if archived {
		return ErrSpaceForbidden
	}
	return nil
}

func fillAgentChannelTx(ctx context.Context, tx *sql.Tx, userID string, conversation *SpaceConversation) error {
	conversation.Readable = conversation.Kind != ChannelKindAgent
	if conversation.Kind != ChannelKindAgent || conversation.AgentID == nil {
		return nil
	}
	var projectID, projectName string
	var reader bool
	err := tx.QueryRowContext(ctx, `SELECT p.id,p.name,
		p.archived_at IS NULL AND EXISTS(SELECT 1 FROM project_members pm WHERE pm.project_id=p.id AND pm.user_id=$3)
		FROM space_agents a JOIN space_projects p ON p.id=a.project_id
		WHERE a.space_id=$1 AND a.agent_id=$2`, conversation.SpaceID, *conversation.AgentID, userID).
		Scan(&projectID, &projectName, &reader)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	conversation.ProjectID = &projectID
	conversation.ProjectName = projectName
	conversation.Readable = userID != "" && reader
	return nil
}

func deleteAgentChannelsTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, agentID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM space_conversations WHERE space_id=$1 AND agent_id=$2 ORDER BY id`, spaceID, agentID)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	iterated := rows.Err()
	if err := rows.Close(); err != nil {
		return err
	}
	if iterated != nil {
		return iterated
	}
	for _, id := range ids {
		participants, err := humanMemberIDsForConversationTx(ctx, tx, id)
		if err != nil {
			return err
		}
		messageIDs, err := messageIDsForConversationTx(ctx, tx, spaceID, id)
		if err != nil {
			return err
		}
		if err := cleanupSpaceMessagesTx(ctx, tx, spaceID, messageIDs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_conversations WHERE id=$1 AND space_id=$2`, id, spaceID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "conversation.deleted", id,
			map[string]any{"conversation_id": id, "participant_user_ids": participants}); err != nil {
			return err
		}
	}
	return nil
}

func deleteProjectAgentChannelsTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, projectID string) error {
	rows, err := tx.QueryContext(ctx, `SELECT agent_id FROM space_agents WHERE space_id=$1 AND project_id=$2 ORDER BY agent_id`, spaceID, projectID)
	if err != nil {
		return err
	}
	agentIDs := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		agentIDs = append(agentIDs, id)
	}
	iterated := rows.Err()
	if err := rows.Close(); err != nil {
		return err
	}
	if iterated != nil {
		return iterated
	}
	for _, agentID := range agentIDs {
		if err := deleteAgentChannelsTx(ctx, tx, spaceID, actorID, agentID); err != nil {
			return err
		}
	}
	return nil
}
