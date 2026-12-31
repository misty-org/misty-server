package db

import (
	"context"
	"database/sql"
	"errors"
)

func (db *Database) JoinSpaceConversation(ctx context.Context, userID, spaceID, conversationID string) (*SpaceConversation, error) {
	if conversationID == "" {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var audience, kind string
		err = tx.QueryRowContext(ctx, `SELECT audience,kind FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			conversationID, spaceID).Scan(&audience, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if audience != ChannelAudienceSpace || kind == ChannelKindVoice {
			return ErrSpaceInvalid
		}
		permissions, _, err := channelPermissionsForTx(ctx, tx, access, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) {
			return ErrSpaceNotFound
		}
		var already bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2)`,
			conversationID, userID).Scan(&already); err != nil {
			return err
		}
		if !already {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
				VALUES($1,$2) ON CONFLICT DO NOTHING`, conversationID, userID); err != nil {
				return err
			}
			var maxSeq int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM space_messages WHERE conversation_id=$1`, conversationID).Scan(&maxSeq); err != nil {
				return err
			}
			if maxSeq > 0 {
				if _, err := tx.ExecContext(ctx, `INSERT INTO read_positions(conversation_id,user_id,read_message_seq)
					VALUES($1,$2,$3) ON CONFLICT(user_id,place_id) DO UPDATE
					SET read_message_seq=GREATEST(read_positions.read_message_seq,excluded.read_message_seq),updated_at=NOW()`,
					conversationID, userID, maxSeq); err != nil {
					return err
				}
			}
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.member_joined", conversationID, map[string]any{
				"conversation_id": conversationID,
				"user_id":         userID,
			}); err != nil {
				return err
			}
			_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, userID, "joined", usernameForSystemTx(ctx, tx, userID)+" joined the channel")
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		if err != nil {
			return err
		}
		out.Joined = true
		return nil
	})
	return out, err
}

func (db *Database) LeaveSpaceConversation(ctx context.Context, userID, spaceID, conversationID string) error {
	if conversationID == "" {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var audience, kind string
		err := tx.QueryRowContext(ctx, `SELECT audience,kind FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			conversationID, spaceID).Scan(&audience, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if audience == ChannelAudienceGroup {
			var isMember bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2)`,
				conversationID, userID).Scan(&isMember); err != nil {
				return err
			}
			if !isMember {
				return ErrSpaceNotFound
			}
			_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, userID, "left", usernameForSystemTx(ctx, tx, userID)+" left the group")
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2`,
				conversationID, userID); err != nil {
				return err
			}
			remaining, err := humanMemberIDsForConversationTx(ctx, tx, conversationID)
			if err != nil {
				return err
			}
			if len(remaining) == 0 {
				return deleteConversationTx(ctx, tx, spaceID, userID, conversationID, []string{userID})
			}
			return recordPrivateConversationEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID)
		}
		if audience != ChannelAudienceSpace || kind == ChannelKindVoice {
			return ErrSpaceInvalid
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2`,
			conversationID, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.member_left", conversationID, map[string]any{
				"conversation_id": conversationID,
				"user_id":         userID,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *Database) AddSpaceConversationMembers(ctx context.Context, actorID, spaceID, conversationID string, userIDs []string) (*SpaceConversation, []string, error) {
	if conversationID == "" {
		return nil, nil, ErrSpaceInvalid
	}
	targets := uniqueSpaceIDs(userIDs)
	if len(targets) == 0 {
		return nil, nil, ErrSpaceInvalid
	}
	var out *SpaceConversation
	added := []string{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		var audience, kind string
		err = tx.QueryRowContext(ctx, `SELECT audience,kind FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			conversationID, spaceID).Scan(&audience, &kind)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if (audience != ChannelAudienceSpace && audience != ChannelAudienceGroup) || kind == ChannelKindVoice {
			return ErrSpaceInvalid
		}
		permissions, _, err := channelPermissionsForTx(ctx, tx, access, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) {
			return ErrSpaceNotFound
		}
		if !permissions.Has(PermissionMessagesWrite) && !permissions.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		var readers map[string]bool
		if audience == ChannelAudienceSpace {
			readers = access.space.readers()[conversationID]
		}
		for _, targetID := range targets {
			var isMember bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`, spaceID, targetID).Scan(&isMember); err != nil {
				return err
			}
			if !isMember {
				return ErrSpaceNotFound
			}
			if audience == ChannelAudienceGroup {
				if blocked, err := blockedEitherWayTx(ctx, tx, actorID, targetID); err != nil {
					return err
				} else if blocked {
					return ErrSpaceForbidden
				}
				var curCount int
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_conversation_members WHERE conversation_id=$1`, conversationID).Scan(&curCount); err != nil {
					return err
				}
				if curCount >= 50 {
					return ErrSpacePeopleLimit
				}
			}
			// Never add someone who lacks read access to a restricted channel unless actor has channels.manage (and even then, they need read permission via overwrites).
			if readers != nil && !readers[targetID] {
				return ErrSpaceForbidden
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
				VALUES($1,$2) ON CONFLICT DO NOTHING`, conversationID, targetID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				added = append(added, targetID)
				if audience == ChannelAudienceGroup {
					_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, actorID, "joined", usernameForSystemTx(ctx, tx, actorID)+" added "+usernameForSystemTx(ctx, tx, targetID)+" to the group")
				} else {
					if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "conversation.member_joined", conversationID, map[string]any{
						"conversation_id": conversationID,
						"user_id":         targetID,
						"added_by":        actorID,
					}); err != nil {
						return err
					}
					_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, actorID, "joined", usernameForSystemTx(ctx, tx, actorID)+" added "+usernameForSystemTx(ctx, tx, targetID)+" to the channel")
				}
			}
		}
		if audience == ChannelAudienceGroup && len(added) > 0 {
			if err := recordPrivateConversationEventTx(ctx, tx, spaceID, actorID, "conversation.updated", conversationID); err != nil {
				return err
			}
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		if err != nil {
			return err
		}
		var actorJoined bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2)`, conversationID, actorID).Scan(&actorJoined)
		out.Joined = actorJoined
		return nil
	})
	return out, added, err
}

func (db *Database) RemoveSpaceConversationMember(ctx context.Context, actorID, spaceID, conversationID, targetUserID string) (*SpaceConversation, error) {
	if conversationID == "" || targetUserID == "" || targetUserID == actorID {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		var audience, createdBy string
		err = tx.QueryRowContext(ctx, `SELECT audience,COALESCE(created_by_user_id,'') FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			conversationID, spaceID).Scan(&audience, &createdBy)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if audience != ChannelAudienceGroup {
			return ErrSpaceInvalid
		}
		var actorInGroup bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2)`, conversationID, actorID).Scan(&actorInGroup); err != nil {
			return err
		}
		if !actorInGroup {
			return ErrSpaceNotFound
		}
		if actorID != createdBy && !access.owner && !access.base.Has(PermissionAdministrator) {
			return ErrSpaceForbidden
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_conversation_members WHERE conversation_id=$1 AND user_id=$2`, conversationID, targetUserID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, actorID, "left", usernameForSystemTx(ctx, tx, actorID)+" removed "+usernameForSystemTx(ctx, tx, targetUserID)+" from the group")
		if err := recordPrivateConversationEventTx(ctx, tx, spaceID, actorID, "conversation.updated", conversationID); err != nil {
			return err
		}
		_ = notifySpaceControlTx(ctx, tx, map[string]any{"type": "direct.changed", "space_id": spaceID, "user_ids": []string{targetUserID}})
		out, err = viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		return err
	})
	return out, err
}
