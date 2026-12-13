package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/spaces"
)

type NewSpaceChannel struct {
	Title        string
	Kind         string
	Audience     string
	AgentID      string
	CategoryID   string
	PeerUserID   string
	Participants []SpaceActorRef
	Overwrites   []SpaceConversationOverwrite
	Repository   ChannelRepository
}

func (db *Database) CreateSpaceConversation(ctx context.Context, userID, spaceID, title string, participantRefs []SpaceActorRef) (*SpaceConversation, error) {
	return db.CreateSpaceConversationWithOverwrites(ctx, userID, spaceID, title, participantRefs, nil)
}

func (db *Database) CreateSpaceConversationWithOverwrites(ctx context.Context, userID, spaceID, title string, participantRefs []SpaceActorRef, overwrites []SpaceConversationOverwrite) (*SpaceConversation, error) {
	return db.createSpaceChannel(ctx, userID, spaceID, NewSpaceChannel{Title: title, Participants: participantRefs, Overwrites: overwrites, Kind: ChannelKindText})
}

func (db *Database) CreateSpaceVoiceChannel(ctx context.Context, userID, spaceID, title string, overwrites []SpaceConversationOverwrite) (*SpaceConversation, error) {
	return db.createSpaceChannel(ctx, userID, spaceID, NewSpaceChannel{Title: title, Overwrites: overwrites, Kind: ChannelKindVoice})
}

func (db *Database) CreateSpaceChannelInCategory(ctx context.Context, userID, spaceID, title string, participantRefs []SpaceActorRef, overwrites []SpaceConversationOverwrite, kind, agentID, categoryID string) (*SpaceConversation, error) {
	return db.createSpaceChannel(ctx, userID, spaceID, NewSpaceChannel{Title: title, Participants: participantRefs,
		Overwrites: overwrites, Kind: kind, AgentID: agentID, CategoryID: categoryID})
}

func (db *Database) CreateSpaceChannel(ctx context.Context, userID, spaceID string, in NewSpaceChannel) (*SpaceConversation, bool, error) {
	audience, err := NormalizeChannelAudience(in.Audience)
	if err != nil {
		return nil, false, err
	}
	in.CategoryID, in.AgentID = strings.TrimSpace(in.CategoryID), strings.TrimSpace(in.AgentID)
	if in.Repository, err = NormalizeChannelRepository(in.Repository); err != nil {
		return nil, false, err
	}
	if in.Repository.URL != "" && audience == ChannelAudienceDirect {
		return nil, false, ErrSpaceInvalid
	}
	switch audience {
	case ChannelAudienceSingle:
		out, err := db.createSingleAgentChannel(ctx, userID, spaceID, in)
		return out, err == nil, err
	case ChannelAudienceDirect:
		return db.createOrOpenDirect(ctx, userID, spaceID, in)
	}
	out, err := db.createSpaceChannel(ctx, userID, spaceID, in)
	return out, err == nil, err
}

func (db *Database) createSpaceChannel(ctx context.Context, userID, spaceID string, in NewSpaceChannel) (*SpaceConversation, error) {
	kind, err := NormalizeChannelKind(in.Kind)
	if err != nil {
		return nil, err
	}
	title, err := normalizeConversationTitle(in.Title)
	if err != nil {
		return nil, err
	}
	agentID, categoryID := strings.TrimSpace(in.AgentID), strings.TrimSpace(in.CategoryID)
	if (kind == ChannelKindAgent) != (agentID != "") || strings.TrimSpace(in.PeerUserID) != "" {
		return nil, ErrSpaceInvalid
	}
	normalized, ok := spaces.NormalizeOverwrites(domainOverwrites(in.Overwrites))
	if !ok {
		return nil, ErrSpaceInvalid
	}
	participants := normalizeSpaceActorRefs(in.Participants)
	if kind != ChannelKindText {
		participants = nil
	}
	out := &SpaceConversation{
		ID: "space_conversation_" + uuid.NewString(), SpaceID: spaceID, Title: title,
		Kind: kind, Audience: ChannelAudienceSpace, CreatedByUserID: userID, VisibleToSpace: true,
	}
	if agentID != "" {
		out.AgentID = &agentID
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := lockSpaceRolesTx(ctx, tx, spaceID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		if !access.owner && !spaces.OverwriteChangesHeld(access.base, nil, normalized) {
			return ErrSpaceForbidden
		}
		if kind == ChannelKindAgent {
			if err := requireMultiAgentTx(ctx, tx, userID, spaceID, agentID); err != nil {
				return err
			}
		}
		if err := requireSpaceRoleIDsTx(ctx, tx, spaceID, normalized); err != nil {
			return err
		}
		if err := validateSpaceActorRefsTx(ctx, tx, userID, spaceID, participants); err != nil {
			return err
		}
		if categoryID, err = channelCategoryOrDefaultTx(ctx, tx, spaceID, categoryID); err != nil {
			return err
		}
		out.CategoryID = &categoryID
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_conversations(id,space_id,title,created_by_user_id,visible_to_space,audience,kind,agent_id,category_id,position)
			VALUES($1,$2,$3,$4,TRUE,'space',$5,NULLIF($6,''),NULLIF($7,''),(SELECT COALESCE(max(position)+1,0) FROM space_conversations
			  WHERE space_id=$2 AND category_id IS NOT DISTINCT FROM NULLIF($7,'')))
			RETURNING position,created_at,updated_at`, out.ID, spaceID, title, userID, kind, agentID, categoryID).
			Scan(&out.Position, &out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		if in.Repository.URL != "" {
			if kind != ChannelKindAgent {
				return ErrSpaceInvalid
			}
			if err := setChannelRepositoryTx(ctx, tx, out.ID, in.Repository); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
			SELECT $1,user_id FROM space_members WHERE space_id=$2`, out.ID, spaceID); err != nil {
			return err
		}
		if err := insertConversationOverwritesTx(ctx, tx, out.ID, normalized); err != nil {
			return err
		}
		if kind == ChannelKindAgent {
			if err := createMainAgentThreadTx(ctx, tx, spaceID, out.ID, userID); err != nil {
				return err
			}
		}
		payload := map[string]any{"conversation_id": out.ID, "title": title, "kind": kind, "audience": ChannelAudienceSpace}
		if agentID != "" {
			payload["agent_id"] = agentID
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.created", out.ID, payload); err != nil {
			return err
		}
		if err := loadSpaceConversationParticipantsTx(ctx, tx, out); err != nil {
			return err
		}
		if err := fillConversationAccessTx(ctx, tx, access, out); err != nil {
			return err
		}
		return fillAgentChannelTx(ctx, tx, userID, out)
	})
	return out, err
}

func channelCategoryOrDefaultTx(ctx context.Context, tx *sql.Tx, spaceID, categoryID string) (string, error) {
	if categoryID == "" {
		return defaultChannelCategoryTx(ctx, tx, spaceID)
	}
	return categoryID, requireSpaceChannelCategoryTx(ctx, tx, spaceID, categoryID)
}

func requireMultiAgentTx(ctx context.Context, tx *sql.Tx, userID, spaceID, agentID string) error {
	if agentID == "" {
		return ErrSpaceInvalid
	}
	var owner, visibility string
	err := tx.QueryRowContext(ctx, `SELECT owner_user_id,visibility FROM space_agents WHERE space_id=$1 AND agent_id=$2 FOR UPDATE`,
		spaceID, agentID).Scan(&owner, &visibility)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSpaceForbidden
	}
	if err != nil {
		return err
	}
	if visibility == VisibilityPublic {
		return nil
	}
	if owner != userID {
		return ErrSpaceForbidden
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_agents SET visibility='public' WHERE space_id=$1 AND agent_id=$2`, spaceID, agentID); err != nil {
		return err
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "item.visibility_changed", agentID,
		map[string]any{"kind": "agent", "visibility": VisibilityPublic})
	return err
}
