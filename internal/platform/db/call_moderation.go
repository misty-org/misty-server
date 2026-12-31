package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/misty-org/misty-server/internal/spaces"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

type CallGrant struct {
	Join   bool
	Speak  bool
	Video  bool
	Screen bool
}

func (db *Database) CallGrant(ctx context.Context, userID, room string) (CallGrant, error) {
	spaceID, channelID, ok := voiceRoomParts(room)
	if !ok {
		return CallGrant{}, nil
	}
	var grant CallGrant
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		permissions, err := voiceChannelPermissionsTx(ctx, tx, userID, spaceID, channelID)
		if err != nil {
			return err
		}
		grant = CallGrant{
			Join:  permissions.Has(PermissionVoiceConnect),
			Speak: permissions.Has(PermissionVoiceSpeak), Video: permissions.Has(PermissionVoiceVideo),
			Screen: permissions.Has(PermissionVoiceScreen),
		}
		if !grant.Join {
			grant = CallGrant{}
		}
		return nil
	})
	return grant, err
}

func voiceChannelPermissionsTx(ctx context.Context, tx *sql.Tx, userID, spaceID, channelID string) (spaces.PermissionSet, error) {
	var callable bool
	err := tx.QueryRowContext(ctx, `SELECT kind IN ('voice','text') OR audience IN ('direct','group') FROM space_conversations WHERE id=$1 AND space_id=$2 AND archived_at IS NULL`,
		channelID, spaceID).Scan(&callable)
	if errors.Is(err, sql.ErrNoRows) {
		return spaces.PermissionSet{}, nil
	}
	if err != nil || !callable {
		return spaces.PermissionSet{}, err
	}
	readable, err := conversationReadableTx(ctx, tx, userID, spaceID, channelID)
	if err != nil || !readable {
		return spaces.PermissionSet{}, err
	}
	permissions, _, err := channelPermissionsTx(ctx, tx, userID, spaceID, channelID)
	if errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) {
		return spaces.PermissionSet{}, nil
	}
	return permissions, err
}

func (db *Database) RequireCallModerator(ctx context.Context, actorID, room, targetID string) error {
	_, err := db.RequireCallModeratorAction(ctx, actorID, room, targetID, "mute", "")
	return err
}

func (db *Database) RequireCallModeratorAction(ctx context.Context, actorID, room, targetID, action, targetChannelID string) (string, error) {
	spaceID, channelID, ok := voiceRoomParts(room)
	if !ok {
		return "", ErrSpaceForbidden
	}
	targetChannelName := ""
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		permissions, err := voiceChannelPermissionsTx(ctx, tx, actorID, spaceID, channelID)
		if err != nil {
			return err
		}
		needed := PermissionVoiceMute
		switch action {
		case "deafen":
			needed = PermissionVoiceDeafen
		case "move":
			needed = PermissionVoiceMove
		}
		if !permissions.Has(needed) {
			return ErrSpaceForbidden
		}
		if err := requireOutrankedMemberTx(ctx, tx, actorID, spaceID, targetID); err != nil {
			return err
		}
		if action == "move" {
			targetChannelID = strings.TrimSpace(targetChannelID)
			if targetChannelID == "" || targetChannelID == channelID {
				return ErrSpaceInvalid
			}
			var kind string
			if err := tx.QueryRowContext(ctx, `SELECT kind,title FROM space_conversations WHERE id=$1 AND space_id=$2 AND archived_at IS NULL`,
				targetChannelID, spaceID).Scan(&kind, &targetChannelName); errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			} else if err != nil {
				return err
			}
			if kind != ChannelKindVoice {
				return ErrSpaceInvalid
			}
			actorDestPerms, err := voiceChannelPermissionsTx(ctx, tx, actorID, spaceID, targetChannelID)
			if err != nil || !actorDestPerms.Has(PermissionVoiceMove) {
				return ErrSpaceForbidden
			}
			targetDestPerms, err := voiceChannelPermissionsTx(ctx, tx, targetID, spaceID, targetChannelID)
			if err != nil || !targetDestPerms.Has(PermissionVoiceConnect) {
				return ErrSpaceForbidden
			}
		}
		return nil
	})
	return targetChannelName, err
}

type CallRingTargetInfo struct {
	Audience         string
	ConversationName string
	CallerName       string
	RecipientUserIDs []string
}

func (db *Database) CallRingTargets(ctx context.Context, callerID, spaceID, conversationID string) (*CallRingTargetInfo, error) {
	out := &CallRingTargetInfo{RecipientUserIDs: []string{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT audience,title FROM space_conversations WHERE id=$1 AND space_id=$2`, conversationID, spaceID).
			Scan(&out.Audience, &out.ConversationName)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(m.nickname,''),NULLIF(u.display_name,''),u.username)
			FROM users u LEFT JOIN space_members m ON m.user_id=u.id AND m.space_id=$2 WHERE u.id=$1`, callerID, spaceID).Scan(&out.CallerName)
		rows, err := tx.QueryContext(ctx, `SELECT cm.user_id FROM space_conversation_members cm
			JOIN users u ON u.id=cm.user_id
			WHERE cm.conversation_id=$1 AND cm.user_id<>$2
			  AND COALESCE(u.status,'online')<>'dnd'
			  AND NOT EXISTS(SELECT 1 FROM user_blocks b WHERE (b.blocker_id=$2 AND b.blocked_id=cm.user_id) OR (b.blocked_id=$2 AND b.blocker_id=cm.user_id))`,
			conversationID, callerID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var uid string
			if err := rows.Scan(&uid); err != nil {
				return err
			}
			out.RecipientUserIDs = append(out.RecipientUserIDs, uid)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) RecordCallSystemMessage(ctx context.Context, spaceID, conversationID, actorID, kind, text string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		_, err := insertSystemMessageTx(ctx, tx, spaceID, conversationID, actorID, kind, text)
		return err
	})
}

func (db *Database) ConversationCallMeta(ctx context.Context, spaceID, conversationID string) (kind string, audience string, userLimit int, err error) {
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		e := tx.QueryRowContext(ctx, `SELECT kind,audience,user_limit FROM space_conversations WHERE id=$1 AND space_id=$2`,
			conversationID, spaceID).Scan(&kind, &audience, &userLimit)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		return e
	})
	return kind, audience, userLimit, err
}

func (db *Database) RecordTextCallStarted(ctx context.Context, spaceID, conversationID, userID string) {
	_ = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var kind, audience string
		if err := tx.QueryRowContext(ctx, `SELECT kind,audience FROM space_conversations WHERE id=$1 AND space_id=$2`,
			conversationID, spaceID).Scan(&kind, &audience); err != nil {
			return err
		}
		if kind != ChannelKindText || audience != ChannelAudienceSpace {
			return nil
		}
		name := usernameForSystemTx(ctx, tx, userID)
		_, err := insertSystemMessageTx(ctx, tx, spaceID, conversationID, userID, "call_started", name+" started a call")
		return err
	})
}

func (db *Database) SetVoiceChannelUserLimit(ctx context.Context, userID, spaceID, conversationID string, userLimit int) (*SpaceConversation, error) {
	if userLimit < 0 || userLimit > 15 {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionChannelsManage); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_conversations SET user_limit=$3,updated_at=NOW() WHERE id=$1 AND space_id=$2 AND kind='voice'`,
			conversationID, spaceID, userLimit)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID, map[string]any{
			"conversation_id": conversationID, "user_limit": userLimit,
		}); err != nil {
			return err
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		return err
	})
	return out, err
}

func (db *Database) SetVoiceChannelStatus(ctx context.Context, userID, spaceID, conversationID, status string) (*SpaceConversation, error) {
	status = strings.TrimSpace(status)
	if utf8.RuneCountInString(status) > 120 {
		return nil, ErrSpaceInvalid
	}
	if status != "" && !wordfilter.Allows(status) {
		return nil, ErrContentNotAllowed
	}
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		perms, kind, err := channelPermissionsForTx(ctx, tx, access, conversationID)
		if err != nil {
			return err
		}
		if kind != ChannelKindVoice {
			return ErrSpaceInvalid
		}
		if !perms.Has(PermissionVoiceConnect) && !perms.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET voice_status=$3,updated_at=NOW() WHERE id=$1 AND space_id=$2`,
			conversationID, spaceID, status); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID, map[string]any{
			"conversation_id": conversationID, "voice_status": status,
		}); err != nil {
			return err
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		return err
	})
	return out, err
}
