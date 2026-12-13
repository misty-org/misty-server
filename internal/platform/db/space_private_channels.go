package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/internal/spaces"
)

func spaceDirectKey(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + ":" + b
}

func directPeerTx(ctx context.Context, tx *sql.Tx, conversationID, userID string) (string, error) {
	var peerID string
	err := tx.QueryRowContext(ctx, `SELECT user_id FROM space_conversation_members WHERE conversation_id=$1 AND user_id<>$2 LIMIT 1`,
		conversationID, userID).Scan(&peerID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return peerID, err
}

func unhideDirectTx(ctx context.Context, tx *sql.Tx, conversationID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE space_conversation_members SET hidden_at=NULL WHERE conversation_id=$1 AND hidden_at IS NOT NULL`, conversationID)
	return err
}

func nextPrivatePositionTx(ctx context.Context, tx *sql.Tx, spaceID, userID, categoryID string) (int, error) {
	var position int
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(cm.position)+1,0) FROM space_conversation_members cm
		JOIN space_conversations c ON c.id=cm.conversation_id
		WHERE c.space_id=$1 AND cm.user_id=$2 AND c.audience<>'space' AND cm.category_id IS NOT DISTINCT FROM NULLIF($3,'')`,
		spaceID, userID, categoryID).Scan(&position)
	return position, err
}

func addPrivateMemberTx(ctx context.Context, tx *sql.Tx, spaceID, conversationID, userID, categoryID string) error {
	categoryID, err := channelCategoryOrDefaultTx(ctx, tx, spaceID, categoryID)
	if err != nil {
		return err
	}
	position, err := nextPrivatePositionTx(ctx, tx, spaceID, userID, categoryID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id,category_id,position)
		VALUES($1,$2,NULLIF($3,''),$4)`, conversationID, userID, categoryID, position)
	return err
}

func (db *Database) createSingleAgentChannel(ctx context.Context, userID, spaceID string, in NewSpaceChannel) (*SpaceConversation, error) {
	if kind := strings.TrimSpace(in.Kind); kind != "" && kind != ChannelKindAgent {
		return nil, ErrSpaceInvalid
	}
	title, err := normalizeConversationTitle(in.Title)
	if err != nil {
		return nil, err
	}
	if in.AgentID == "" || len(in.Overwrites) > 0 || strings.TrimSpace(in.PeerUserID) != "" {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceConversation
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionChannelsCreateSingle) {
			return ErrSpaceForbidden
		}
		if err := requireAgentChannelAgentTx(ctx, tx, userID, spaceID, in.AgentID); err != nil {
			return err
		}
		id := "space_conversation_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversations(id,space_id,title,created_by_user_id,visible_to_space,audience,kind,agent_id)
			VALUES($1,$2,$3,$4,FALSE,'single','agent',$5)`, id, spaceID, title, userID, in.AgentID); err != nil {
			return err
		}
		if in.Repository.URL != "" {
			if err := setChannelRepositoryTx(ctx, tx, id, in.Repository); err != nil {
				return err
			}
		}
		if err := addPrivateMemberTx(ctx, tx, spaceID, id, userID, in.CategoryID); err != nil {
			return err
		}
		if err := createMainAgentThreadTx(ctx, tx, spaceID, id, userID); err != nil {
			return err
		}
		if err := recordPrivateConversationEventTx(ctx, tx, spaceID, userID, "conversation.created", id); err != nil {
			return err
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, id)
		return err
	})
	return out, err
}

func (db *Database) createOrOpenDirect(ctx context.Context, userID, spaceID string, in NewSpaceChannel) (*SpaceConversation, bool, error) {
	if kind := strings.TrimSpace(in.Kind); kind != "" && kind != ChannelKindText {
		return nil, false, ErrSpaceInvalid
	}
	peerID := strings.TrimSpace(in.PeerUserID)
	if peerID == "" || peerID == userID || in.AgentID != "" || len(in.Overwrites) > 0 {
		return nil, false, ErrSpaceInvalid
	}
	key := spaceDirectKey(userID, peerID)
	var out *SpaceConversation
	created := false
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionDirectStart) {
			return ErrSpaceForbidden
		}
		var peerName string
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(u.username,''),u.email) FROM space_members m JOIN users u ON u.id=m.user_id
			WHERE m.space_id=$1 AND m.user_id=$2`, spaceID, peerID).Scan(&peerName)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if blocked, err := blockedEitherWayTx(ctx, tx, userID, peerID); err != nil || blocked {
			if err == nil {
				err = ErrSpaceForbidden
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:direct:"+spaceID+":"+key); err != nil {
			return err
		}
		var id string
		err = tx.QueryRowContext(ctx, `SELECT id FROM space_conversations WHERE space_id=$1 AND direct_key=$2 AND left_at IS NULL`,
			spaceID, key).Scan(&id)
		switch {
		case err == nil:
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversation_members SET hidden_at=NULL WHERE conversation_id=$1 AND user_id=$2`, id, userID); err != nil {
				return err
			}
		case errors.Is(err, sql.ErrNoRows):
			if peerName == "" || len([]rune(peerName)) > 80 {
				peerName = "Direct chat"
			}
			id, created = "space_conversation_"+uuid.NewString(), true
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversations(id,space_id,title,created_by_user_id,visible_to_space,audience,kind,direct_key)
				VALUES($1,$2,$3,$4,FALSE,'direct','text',$5)`, id, spaceID, peerName, userID, key); err != nil {
				return err
			}
			if err := addPrivateMemberTx(ctx, tx, spaceID, id, userID, in.CategoryID); err != nil {
				return err
			}
			if err := addPrivateMemberTx(ctx, tx, spaceID, id, peerID, ""); err != nil {
				return err
			}
			if err := recordPrivateConversationEventTx(ctx, tx, spaceID, userID, "conversation.created", id); err != nil {
				return err
			}
		default:
			return err
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, id)
		return err
	})
	return out, created, err
}

func viewedConversationTx(ctx context.Context, tx *sql.Tx, access *memberAccess, spaceID, conversationID string) (*SpaceConversation, error) {
	out, err := loadSpaceConversationForTx(ctx, tx, spaceID, conversationID, access.userID)
	if err != nil {
		return nil, err
	}
	if err := fillConversationAccessTx(ctx, tx, access, out); err != nil {
		return nil, err
	}
	return out, fillAgentChannelTx(ctx, tx, access.userID, out)
}

func (db *Database) HideSpaceConversation(ctx context.Context, userID, spaceID, conversationID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var audience string
		var member bool
		err := tx.QueryRowContext(ctx, `SELECT c.audience,EXISTS(SELECT 1 FROM space_conversation_members cm
			WHERE cm.conversation_id=c.id AND cm.user_id=$3) FROM space_conversations c WHERE c.id=$1 AND c.space_id=$2`,
			conversationID, spaceID, userID).Scan(&audience, &member)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !member) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if audience != ChannelAudienceDirect {
			return ErrSpaceInvalid
		}
		_, err = tx.ExecContext(ctx, `UPDATE space_conversation_members SET hidden_at=now() WHERE conversation_id=$1 AND user_id=$2`, conversationID, userID)
		return err
	})
}

func (db *Database) MakeSpaceChannelMulti(ctx context.Context, userID, spaceID, conversationID string, overwrites []SpaceConversationOverwrite) (*SpaceConversation, error) {
	normalized, ok := spaces.NormalizeOverwrites(domainOverwrites(overwrites))
	if !ok {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := lockSpaceRolesTx(ctx, tx, spaceID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var audience, creator, title string
		var agentID, categoryID sql.NullString
		var member bool
		err = tx.QueryRowContext(ctx, `SELECT c.audience,COALESCE(c.created_by_user_id,''),c.title,c.agent_id,cm.category_id,cm.user_id IS NOT NULL
			FROM space_conversations c LEFT JOIN space_conversation_members cm ON cm.conversation_id=c.id AND cm.user_id=$3
			WHERE c.id=$1 AND c.space_id=$2 FOR UPDATE OF c`, conversationID, spaceID, userID).
			Scan(&audience, &creator, &title, &agentID, &categoryID, &member)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		switch {
		case audience == ChannelAudienceSpace:
			return ErrSpaceInvalid
		case !member || (audience == ChannelAudienceSingle && creator != userID):
			return ErrSpaceNotFound
		case audience != ChannelAudienceSingle:
			return ErrSpaceInvalid
		case !access.base.Has(PermissionChannelsManage):
			return ErrSpaceForbidden
		case !access.owner && !spaces.OverwriteChangesHeld(access.base, nil, normalized):
			return ErrSpaceForbidden
		}
		if err := requireSpaceRoleIDsTx(ctx, tx, spaceID, normalized); err != nil {
			return err
		}
		if err := requireMultiAgentTx(ctx, tx, userID, spaceID, agentID.String); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_conversation_overwrites WHERE conversation_id=$1`, conversationID); err != nil {
			return err
		}
		if err := insertConversationOverwritesTx(ctx, tx, conversationID, normalized); err != nil {
			return err
		}
		category, err := channelCategoryOrDefaultTx(ctx, tx, spaceID, categoryID.String)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET audience='space',visible_to_space=TRUE,category_id=$3,
			position=(SELECT COALESCE(max(position)+1,0) FROM space_conversations WHERE space_id=$2 AND category_id=$3),updated_at=now()
			WHERE id=$1 AND space_id=$2`, conversationID, spaceID, category); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversation_members SET category_id=NULL,position=0,hidden_at=NULL
			WHERE conversation_id=$1`, conversationID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
			SELECT $1,user_id FROM space_members WHERE space_id=$2 ON CONFLICT DO NOTHING`, conversationID, spaceID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.created", conversationID, map[string]any{
			"conversation_id": conversationID, "title": title, "kind": ChannelKindAgent, "audience": ChannelAudienceSpace,
			"agent_id": agentID.String, "shared": true,
		}); err != nil {
			return err
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		return err
	})
	return out, err
}

func idsTx(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func dropMemberPrivateChannelsTx(ctx context.Context, tx *sql.Tx, spaceID, userID, actorID string) error {
	singles, err := idsTx(ctx, tx, `SELECT id FROM space_conversations WHERE space_id=$1 AND audience='single' AND created_by_user_id=$2
		ORDER BY id FOR UPDATE`, spaceID, userID)
	if err != nil {
		return err
	}
	for _, id := range singles {
		if err := deleteConversationTx(ctx, tx, spaceID, actorID, id, []string{userID}); err != nil {
			return err
		}
	}
	directs, err := idsTx(ctx, tx, `SELECT c.id FROM space_conversations c JOIN space_conversation_members cm
		ON cm.conversation_id=c.id AND cm.user_id=$2 WHERE c.space_id=$1 AND c.audience='direct' ORDER BY c.id FOR UPDATE OF c`, spaceID, userID)
	if err != nil {
		return err
	}
	for _, id := range directs {
		peerID, err := directPeerTx(ctx, tx, id, userID)
		if err != nil {
			return err
		}
		if peerID == "" {
			if err := deleteConversationTx(ctx, tx, spaceID, actorID, id, []string{userID}); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET left_user_id=$2,left_at=now(),direct_key=NULL,updated_at=now()
			WHERE id=$1 AND left_at IS NULL`, id, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2`, id, userID); err != nil {
			return err
		}
		if err := recordPrivateConversationEventTx(ctx, tx, spaceID, actorID, "conversation.updated", id); err != nil {
			return err
		}
	}
	return nil
}

func recordPrivateConversationEventTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, eventType, conversationID string) error {
	members, err := humanMemberIDsForConversationTx(ctx, tx, conversationID)
	if err != nil {
		return err
	}
	for _, memberID := range members {
		if err := recordViewerConversationEventTx(ctx, tx, spaceID, actorID, eventType, conversationID, memberID); err != nil {
			return err
		}
	}
	return nil
}

func recordViewerConversationEventTx(ctx context.Context, tx *sql.Tx, spaceID, actorID, eventType, conversationID, viewerID string) error {
	access, err := memberAccessTx(ctx, tx, spaceID, viewerID)
	if errors.Is(err, ErrSpaceNotFound) || errors.Is(err, ErrSpaceForbidden) {
		return nil
	}
	if err != nil {
		return err
	}
	conversation, err := viewedConversationTx(ctx, tx, access, spaceID, conversationID)
	if err != nil {
		return err
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, eventType, conversationID, spaceConversationEvent{
		ConversationID: conversationID, SpaceConversation: *conversation, Permissions: conversation.Permissions, ViewerUserID: viewerID,
	})
	return err
}

func privateViewer(audience, userID string) string {
	if rolesApply(audience) {
		return ""
	}
	return userID
}
