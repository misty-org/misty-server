package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/spaces"
)

func containsPermission(list []string, target string) bool {
	for _, p := range list {
		if p == target {
			return true
		}
	}
	return false
}

func (db *Database) SetSpaceConversationArchived(ctx context.Context, userID, spaceID, conversationID string, archived bool) (*SpaceConversation, error) {
	if conversationID == "" {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(spaces.PermissionChannelsArchive) && !access.base.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		var audience string
		var curArchived bool
		if err := tx.QueryRowContext(ctx, `SELECT audience,archived_at IS NOT NULL FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			conversationID, spaceID).Scan(&audience, &curArchived); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if audience != ChannelAudienceSpace {
			return ErrSpaceInvalid
		}
		if archived {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET archived_at=COALESCE(archived_at,NOW()),archived_by_user_id=$1,updated_at=NOW() WHERE id=$2`,
				userID, conversationID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET archived_at=NULL,archived_by_user_id=NULL,updated_at=NOW() WHERE id=$1`,
				conversationID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET access_version=nextval('space_access_versions') WHERE id=$1`, spaceID); err != nil {
			return err
		}
		if curArchived != archived {
			verb := "archived"
			if !archived {
				verb = "unarchived"
			}
			_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, userID, verb, usernameForSystemTx(ctx, tx, userID)+" "+verb+" the channel")
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID, map[string]any{
			"conversation_id": conversationID,
			"archived":        archived,
		}); err != nil {
			return err
		}
		access, err = memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		return err
	})
	return out, err
}

func (db *Database) DuplicateSpaceConversation(ctx context.Context, userID, spaceID, sourceID, newTitle string) (*SpaceConversation, error) {
	if sourceID == "" {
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
		if !access.base.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		perms, _, err := channelPermissionsForTx(ctx, tx, access, sourceID)
		if err != nil {
			return err
		}
		if !perms.Has(PermissionMessagesRead) {
			return ErrSpaceNotFound
		}
		var srcTitle, srcTopic, srcKind, srcAudience string
		var srcAnnouncement bool
		var srcCategory sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT title,topic,kind,audience,is_announcement,category_id
			FROM space_conversations WHERE id=$1 AND space_id=$2`, sourceID, spaceID).
			Scan(&srcTitle, &srcTopic, &srcKind, &srcAudience, &srcAnnouncement, &srcCategory); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		if srcAudience != ChannelAudienceSpace {
			return ErrSpaceInvalid
		}
		title := strings.TrimSpace(newTitle)
		if title == "" {
			title = srcTitle + "-copy"
			if utf8.RuneCountInString(title) > 80 {
				runes := []rune(srcTitle)
				title = string(runes[:min(len(runes), 75)]) + "-copy"
			}
		}
		title, err = normalizeConversationTitle(title)
		if err != nil {
			return err
		}
		newID := "space_conversation_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversations(id,space_id,title,topic,created_by_user_id,visible_to_space,audience,kind,is_announcement,category_id,position)
			VALUES($1,$2,$3,$4,$5,TRUE,'space',$6,$7,NULLIF($8,''),(SELECT COALESCE(max(position)+1,0) FROM space_conversations
			  WHERE space_id=$2 AND category_id IS NOT DISTINCT FROM NULLIF($8,'')))`,
			newID, spaceID, title, srcTopic, userID, srcKind, srcAnnouncement, srcCategory.String); err != nil {
			return err
		}
		if srcKind != ChannelKindVoice {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`,
				newID, userID); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO permissions(conversation_id,role_id,user_id,allow,deny)
			SELECT $1,role_id,user_id,allow,deny FROM permissions WHERE conversation_id=$2`, newID, sourceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET access_version=nextval('space_access_versions') WHERE id=$1`, spaceID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.created", newID, map[string]any{
			"conversation_id": newID, "title": title, "kind": srcKind, "audience": ChannelAudienceSpace,
		}); err != nil {
			return err
		}
		access, err = memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, newID)
		if err == nil {
			out.Joined = true
		}
		return err
	})
	return out, err
}

func loadCategoryOverwritesTx(ctx context.Context, tx *sql.Tx, spaceID string) (map[string][]SpaceConversationOverwrite, error) {
	out := map[string][]SpaceConversationOverwrite{}
	rows, err := tx.QueryContext(ctx, `SELECT cp.category_id,COALESCE(cp.role_id::text,''),COALESCE(cp.user_id,''),cp.allow,cp.deny
		FROM space_category_permissions cp
		JOIN space_channel_categories cc ON cc.id=cp.category_id
		WHERE cc.space_id=$1`, spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var catID string
		var ov SpaceConversationOverwrite
		if err := rows.Scan(&catID, &ov.RoleID, &ov.UserID, pq.Array(&ov.Allow), pq.Array(&ov.Deny)); err != nil {
			return nil, err
		}
		out[catID] = append(out[catID], ov)
	}
	return out, rows.Err()
}

func (db *Database) SetSpaceChannelCategoryOverwrites(ctx context.Context, userID, spaceID, categoryID string, overwrites []SpaceConversationOverwrite) (*SpaceChannelCategory, error) {
	normalized, ok := spaces.NormalizeOverwrites(domainOverwrites(overwrites))
	if !ok {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceChannelCategory
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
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
		if _, err := loadSpaceChannelCategoryTx(ctx, tx, spaceID, categoryID); err != nil {
			return err
		}
		if err := requireSpaceRoleIDsTx(ctx, tx, spaceID, normalized); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_category_permissions WHERE category_id=$1`, categoryID); err != nil {
			return err
		}
		for _, ov := range normalized {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_category_permissions(category_id,role_id,user_id,allow,deny)
				VALUES($1,NULLIF($2,'')::uuid,NULLIF($3,''),$4,$5)`,
				categoryID, ov.RoleID, ov.UserID, pq.Array(ov.Allow), pq.Array(ov.Deny)); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET access_version=nextval('space_access_versions') WHERE id=$1`, spaceID); err != nil {
			return err
		}
		loaded, err := loadSpaceChannelCategoryTx(ctx, tx, spaceID, categoryID)
		if err != nil {
			return err
		}
		loaded.Overwrites = shownOverwrites(normalized)
		out = loaded
		return recordChannelCategoryEventTx(ctx, tx, spaceID, userID, "channel_category.updated", categoryID)
	})
	return out, err
}
