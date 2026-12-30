package db

import (
	"context"
	"database/sql"
	"strings"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/spaces"
)

type NewSpaceChannel struct {
	Title              string
	Kind               string
	Audience           string
	CategoryID         string
	PeerUserID         string
	ParticipantUserIDs []string
	Participants       []SpaceActorRef
	Overwrites         []SpaceConversationOverwrite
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

func (db *Database) CreateSpaceChannelInCategory(ctx context.Context, userID, spaceID, title string, participantRefs []SpaceActorRef, overwrites []SpaceConversationOverwrite, kind, categoryID string) (*SpaceConversation, error) {
	return db.createSpaceChannel(ctx, userID, spaceID, NewSpaceChannel{Title: title, Participants: participantRefs,
		Overwrites: overwrites, Kind: kind, CategoryID: categoryID})
}

func (db *Database) CreateSpaceChannel(ctx context.Context, userID, spaceID string, in NewSpaceChannel) (*SpaceConversation, bool, error) {
	audience, err := NormalizeChannelAudience(in.Audience)
	if err != nil {
		return nil, false, err
	}
	in.CategoryID = strings.TrimSpace(in.CategoryID)
	switch audience {
	case ChannelAudienceDirect:
		return db.createOrOpenDirect(ctx, userID, spaceID, in)
	case ChannelAudienceGroup:
		out, err := db.createSpaceGroup(ctx, userID, spaceID, in)
		return out, err == nil, err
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
	categoryID := strings.TrimSpace(in.CategoryID)
	if strings.TrimSpace(in.PeerUserID) != "" {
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
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_conversations(id,space_id,title,created_by_user_id,visible_to_space,audience,kind,category_id,position)
			VALUES($1,$2,$3,$4,TRUE,'space',$5,NULLIF($6,''),(SELECT COALESCE(max(position)+1,0) FROM space_conversations
			  WHERE space_id=$2 AND category_id IS NOT DISTINCT FROM NULLIF($6,'')))
			RETURNING position,created_at,updated_at`, out.ID, spaceID, title, userID, kind, categoryID).
			Scan(&out.Position, &out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
			SELECT $1,user_id FROM space_members WHERE space_id=$2`, out.ID, spaceID); err != nil {
			return err
		}
		if err := insertConversationOverwritesTx(ctx, tx, out.ID, normalized); err != nil {
			return err
		}
		payload := map[string]any{"conversation_id": out.ID, "title": title, "kind": kind, "audience": ChannelAudienceSpace}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.created", out.ID, payload); err != nil {
			return err
		}
		if access, err = memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := loadParticipantsTx(ctx, tx, access.space, out); err != nil {
			return err
		}
		return fillConversationAccessTx(ctx, tx, access, out)
	})
	return out, err
}

func channelCategoryOrDefaultTx(ctx context.Context, tx *sql.Tx, spaceID, categoryID string) (string, error) {
	if categoryID == "" {
		return defaultChannelCategoryTx(ctx, tx, spaceID)
	}
	return categoryID, requireSpaceChannelCategoryTx(ctx, tx, spaceID, categoryID)
}
