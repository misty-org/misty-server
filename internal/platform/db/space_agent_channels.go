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

	ChannelAudienceSpace  = spaces.AudienceSpace
	ChannelAudienceSingle = spaces.AudienceSingle
	ChannelAudienceDirect = spaces.AudienceDirect
)

func isChannelKind(kind string) bool {
	return kind == ChannelKindText || kind == ChannelKindVoice || kind == ChannelKindAgent
}

func rolesApply(audience string) bool { return audience == ChannelAudienceSpace }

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

func NormalizeChannelAudience(audience string) (string, error) {
	switch audience = strings.TrimSpace(audience); audience {
	case "":
		return ChannelAudienceSpace, nil
	case ChannelAudienceSpace, ChannelAudienceSingle, ChannelAudienceDirect:
		return audience, nil
	}
	return "", ErrSpaceInvalid
}

func agentChannelReaderTx(ctx context.Context, tx *sql.Tx, userID, conversationID string) (bool, error) {
	var reader bool
	err := tx.QueryRowContext(ctx, `SELECT misty_can_read_space_conversation($1,$2)`, conversationID, userID).Scan(&reader)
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
	return nil
}

const (
	AgentUnavailableRemoved = "removed"
	AgentUnavailablePrivate = "private"
)

func fillAgentChannelTx(ctx context.Context, tx *sql.Tx, userID string, conversation *SpaceConversation) error {
	conversation.Readable = true
	if conversation.Kind != ChannelKindAgent {
		return nil
	}
	if err := fillChannelRepositoryTx(ctx, tx, conversation); err != nil {
		return err
	}
	if conversation.AgentID == nil {
		conversation.AgentUnavailable = AgentUnavailableRemoved
		return nil
	}
	var projectID, projectName sql.NullString
	var hidden, inProject, outsider bool
	err := tx.QueryRowContext(ctx, `SELECT p.id,p.name,a.visibility<>'public' AND a.private_viewer_id IS DISTINCT FROM $3,a.project_id IS NOT NULL,
		`+agentProjectOutsiderSQL("a.project_id", "$3")+`
		FROM space_agents a LEFT JOIN space_projects p ON p.id=a.project_id AND p.archived_at IS NULL
		WHERE a.space_id=$1 AND a.agent_id=$2`, conversation.SpaceID, *conversation.AgentID, userID).
		Scan(&projectID, &projectName, &hidden, &inProject, &outsider)
	if errors.Is(err, sql.ErrNoRows) {
		conversation.AgentUnavailable = AgentUnavailableRemoved
		return nil
	}
	if err != nil {
		return err
	}
	if hidden {
		conversation.AgentUnavailable = AgentUnavailablePrivate
	}
	if inProject {
		member := !outsider
		conversation.ProjectMember = &member
	}
	if projectID.Valid {
		id := projectID.String
		conversation.ProjectID = &id
		conversation.ProjectName = projectName.String
	}
	return nil
}

func announcePrivateChannelsTx(ctx context.Context, tx *sql.Tx, spaceID, actorID string, ids []string) error {
	for _, id := range ids {
		if err := recordPrivateConversationEventTx(ctx, tx, spaceID, actorID, "conversation.updated", id); err != nil {
			return err
		}
	}
	return nil
}

func deleteChannelsTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, query string, args ...any) error {
	ids, err := idsTx(ctx, tx, query, append([]any{spaceID}, args...)...)
	if err != nil {
		return err
	}
	for _, id := range ids {
		participants, err := humanMemberIDsForConversationTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := deleteConversationTx(ctx, tx, spaceID, actorID, id, participants); err != nil {
			return err
		}
	}
	return nil
}

func deleteProjectAgentChannelsTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, projectID string) ([]string, error) {
	if err := deleteChannelsTx(ctx, tx, spaceID, actorID, `SELECT c.id FROM space_conversations c
		JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
		WHERE c.space_id=$1 AND a.project_id=$2 AND c.audience<>'single' ORDER BY c.id`, projectID); err != nil {
		return nil, err
	}
	return idsTx(ctx, tx, `SELECT c.id FROM space_conversations c
		JOIN space_agents a ON a.space_id=c.space_id AND a.agent_id=c.agent_id
		WHERE c.space_id=$1 AND a.project_id=$2 AND c.audience='single' ORDER BY c.id`, spaceID, projectID)
}
