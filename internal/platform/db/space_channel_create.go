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
	Topic              string
	Kind               string
	Audience           string
	IsAnnouncement     bool
	ForumGuidelines    string
	ForumRequireTag    bool
	ForumDefaultLayout string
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
	topic, err := normalizeConversationTopic(in.Topic)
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
		in.IsAnnouncement = false
	}
	forumLayout := "list"
	forumGuidelines := ""
	forumRequireTag := false
	if kind == ChannelKindForum {
		forumGuidelines = strings.TrimSpace(in.ForumGuidelines)
		if len([]rune(forumGuidelines)) > 2000 {
			return nil, ErrSpaceInvalid
		}
		forumRequireTag = in.ForumRequireTag
		if in.ForumDefaultLayout == "gallery" {
			forumLayout = "gallery"
		}
	}
	out := &SpaceConversation{
		ID: "space_conversation_" + uuid.NewString(), SpaceID: spaceID, Title: title, Topic: topic,
		Kind: kind, Audience: ChannelAudienceSpace, IsAnnouncement: in.IsAnnouncement,
		ForumGuidelines: forumGuidelines, ForumRequireTag: forumRequireTag, ForumDefaultLayout: forumLayout,
		CreatedByUserID: userID, VisibleToSpace: true,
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
		if in.IsAnnouncement && access.everyoneRoleID != "" {
			hasEveryone := false
			for idx := range normalized {
				if normalized[idx].RoleID == access.everyoneRoleID {
					hasEveryone = true
					if !containsPermission(normalized[idx].Deny, PermissionMessagesWrite) {
						normalized[idx].Deny = append(normalized[idx].Deny, PermissionMessagesWrite)
					}
					break
				}
			}
			if !hasEveryone {
				normalized = append(normalized, spaces.Overwrite{
					RoleID: access.everyoneRoleID,
					Deny:   []string{PermissionMessagesWrite},
				})
			}
			normalized, _ = spaces.NormalizeOverwrites(normalized)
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
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_conversations(id,space_id,title,topic,created_by_user_id,visible_to_space,audience,kind,is_announcement,forum_guidelines,forum_require_tag,forum_default_layout,category_id,position)
			VALUES($1,$2,$3,$4,$5,TRUE,'space',$6,$7,$8,$9,$10,NULLIF($11,''),(SELECT COALESCE(max(position)+1,0) FROM space_conversations
			  WHERE space_id=$2 AND category_id IS NOT DISTINCT FROM NULLIF($11,'')))
			RETURNING position,created_at,updated_at`, out.ID, spaceID, title, topic, userID, kind, in.IsAnnouncement, forumGuidelines, forumRequireTag, forumLayout, categoryID).
			Scan(&out.Position, &out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		if err := insertConversationOverwritesTx(ctx, tx, out.ID, normalized); err != nil {
			return err
		}
		if access, err = memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if kind != ChannelKindVoice {
			readers := access.space.readers()[out.ID]
			initialMembers := []string{userID}
			seen := map[string]bool{userID: true}
			for memberID := range access.space.members {
				if !seen[memberID] && (readers == nil || readers[memberID]) {
					seen[memberID] = true
					initialMembers = append(initialMembers, memberID)
				}
			}
			for _, id := range in.ParticipantUserIDs {
				id = strings.TrimSpace(id)
				if id != "" && !seen[id] {
					seen[id] = true
					initialMembers = append(initialMembers, id)
				}
			}
			for _, ref := range participants {
				if ref.UserID != "" && !seen[ref.UserID] {
					seen[ref.UserID] = true
					initialMembers = append(initialMembers, ref.UserID)
				}
			}
			for _, memberID := range initialMembers {
				if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
					SELECT $1,sm.user_id FROM space_members sm WHERE sm.space_id=$2 AND sm.user_id=$3
					ON CONFLICT DO NOTHING`, out.ID, spaceID, memberID); err != nil {
					return err
				}
			}
		}
		out.Joined = true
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
