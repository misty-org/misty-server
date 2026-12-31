package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/spaces"
	"github.com/misty-org/misty-server/internal/wordfilter"
)

const maxForumTagsPerChannel = 20

type SpaceForumTag struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversation_id"`
	Name           string    `json:"name"`
	Emoji          string    `json:"emoji,omitempty"`
	Moderated      bool      `json:"moderated,omitempty"`
	Position       int       `json:"position"`
	CreatedAt      time.Time `json:"created_at"`
}

func loadForumTagsTx(ctx context.Context, tx *sql.Tx, conversations ...*SpaceConversation) error {
	forumIDs := []string{}
	byID := map[string]*SpaceConversation{}
	for _, c := range conversations {
		if c.Kind == ChannelKindForum {
			c.ForumTags = []SpaceForumTag{}
			forumIDs = append(forumIDs, c.ID)
			byID[c.ID] = c
		}
	}
	if len(forumIDs) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,conversation_id,name,emoji,moderated,position,created_at
		FROM space_forum_tags WHERE conversation_id=ANY($1) ORDER BY position,created_at,id`, pq.Array(forumIDs))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var tag SpaceForumTag
		if err := rows.Scan(&tag.ID, &tag.ConversationID, &tag.Name, &tag.Emoji, &tag.Moderated, &tag.Position, &tag.CreatedAt); err != nil {
			return err
		}
		if conv := byID[tag.ConversationID]; conv != nil {
			conv.ForumTags = append(conv.ForumTags, tag)
		}
	}
	return rows.Err()
}

func loadThreadTagsTx(ctx context.Context, tx *sql.Tx, threads []SpaceThread) error {
	if len(threads) == 0 {
		return nil
	}
	ids := make([]string, len(threads))
	for i := range threads {
		ids[i] = threads[i].Root.ID
	}
	rows, err := tx.QueryContext(ctx, `SELECT root_message_id,tag_id FROM space_thread_tags WHERE root_message_id=ANY($1)`, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	byRoot := map[string][]string{}
	for rows.Next() {
		var rootID, tagID string
		if err := rows.Scan(&rootID, &tagID); err != nil {
			return err
		}
		byRoot[rootID] = append(byRoot[rootID], tagID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range threads {
		if tags := byRoot[threads[i].Root.ID]; len(tags) > 0 {
			threads[i].TagIDs = tags
		}
	}
	return nil
}

func (db *Database) UpdateForumSettings(ctx context.Context, userID, spaceID, conversationID string, guidelines *string, requireTag *bool, defaultLayout *string) (*SpaceConversation, error) {
	if guidelines == nil && requireTag == nil && defaultLayout == nil {
		return nil, ErrSpaceInvalid
	}
	if guidelines != nil && utf8.RuneCountInString(strings.TrimSpace(*guidelines)) > 2000 {
		return nil, ErrSpaceInvalid
	}
	if defaultLayout != nil && *defaultLayout != "list" && *defaultLayout != "gallery" {
		return nil, ErrSpaceInvalid
	}
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		perms, _, err := channelPermissionsForTx(ctx, tx, access, conversationID)
		if err != nil {
			return err
		}
		if !perms.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		var kind, curGuidelines, curLayout string
		var curRequire bool
		if err := tx.QueryRowContext(ctx, `SELECT kind,forum_guidelines,forum_require_tag,forum_default_layout
			FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`, conversationID, spaceID).
			Scan(&kind, &curGuidelines, &curRequire, &curLayout); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		if kind != ChannelKindForum {
			return ErrSpaceInvalid
		}
		if guidelines != nil {
			curGuidelines = strings.TrimSpace(*guidelines)
		}
		if requireTag != nil {
			curRequire = *requireTag
		}
		if defaultLayout != nil {
			curLayout = *defaultLayout
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversations
			SET forum_guidelines=$1,forum_require_tag=$2,forum_default_layout=$3,updated_at=NOW()
			WHERE id=$4`, curGuidelines, curRequire, curLayout, conversationID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID, map[string]any{
			"conversation_id": conversationID,
		}); err != nil {
			return err
		}
		loaded, err := viewedConversationTx(ctx, tx, access, spaceID, conversationID)
		if err != nil {
			return err
		}
		if err := loadForumTagsTx(ctx, tx, loaded); err != nil {
			return err
		}
		out = loaded
		return nil
	})
	return out, err
}

func (db *Database) CreateForumTag(ctx context.Context, userID, spaceID, conversationID, name, emoji string, moderated bool) (*SpaceForumTag, error) {
	name = strings.TrimSpace(name)
	emoji = strings.TrimSpace(emoji)
	if name == "" || utf8.RuneCountInString(name) > 40 || utf8.RuneCountInString(emoji) > 8 {
		return nil, ErrSpaceInvalid
	}
	if !wordfilter.Allows(name) {
		return nil, ErrContentNotAllowed
	}
	out := &SpaceForumTag{ID: "ftag_" + uuid.NewString(), ConversationID: conversationID, Name: name, Emoji: emoji, Moderated: moderated}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		perms, _, err := channelPermissionsForTx(ctx, tx, access, conversationID)
		if err != nil {
			return err
		}
		if !perms.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		var kind string
		if err := tx.QueryRowContext(ctx, `SELECT kind FROM space_conversations WHERE id=$1 AND space_id=$2`, conversationID, spaceID).Scan(&kind); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		if kind != ChannelKindForum {
			return ErrSpaceInvalid
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_forum_tags WHERE conversation_id=$1`, conversationID).Scan(&count); err != nil {
			return err
		}
		if count >= maxForumTagsPerChannel {
			return ErrSpaceLimit
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_forum_tags(id,conversation_id,space_id,name,emoji,moderated,position)
			VALUES($1,$2,$3,$4,$5,$6,(SELECT COALESCE(max(position)+1,0) FROM space_forum_tags WHERE conversation_id=$2))
			RETURNING position,created_at`, out.ID, conversationID, spaceID, name, emoji, moderated).
			Scan(&out.Position, &out.CreatedAt); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID, map[string]any{"conversation_id": conversationID})
		return err
	})
	return out, err
}

func (db *Database) DeleteForumTag(ctx context.Context, userID, spaceID, conversationID, tagID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		perms, _, err := channelPermissionsForTx(ctx, tx, access, conversationID)
		if err != nil {
			return err
		}
		if !perms.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_forum_tags WHERE id=$1 AND conversation_id=$2 AND space_id=$3`, tagID, conversationID, spaceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID, map[string]any{"conversation_id": conversationID})
		return err
	})
}

func validateForumTagIDsTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string, tagIDs []string) ([]string, error) {
	clean := uniqueSpaceIDs(tagIDs)
	if len(clean) > 5 {
		return nil, ErrSpaceInvalid
	}
	var kind string
	var requireTag bool
	if err := tx.QueryRowContext(ctx, `SELECT kind,forum_require_tag FROM space_conversations WHERE id=$1 AND space_id=$2`, conversationID, spaceID).
		Scan(&kind, &requireTag); err != nil {
		return nil, err
	}
	if kind != ChannelKindForum {
		return nil, nil
	}
	if requireTag && len(clean) == 0 {
		return nil, ErrSpaceInvalid
	}
	if len(clean) == 0 {
		return nil, nil
	}
	perms, err := messagePermissionsTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return nil, err
	}
	canMod := perms.Has(spaces.PermissionThreadsManage) || perms.Has(PermissionChannelsManage) || perms.Has(PermissionAdministrator)
	rows, err := tx.QueryContext(ctx, `SELECT id,moderated FROM space_forum_tags WHERE conversation_id=$1 AND id=ANY($2)`, conversationID, pq.Array(clean))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	valid := []string{}
	for rows.Next() {
		var id string
		var moderated bool
		if err := rows.Scan(&id, &moderated); err != nil {
			return nil, err
		}
		if moderated && !canMod {
			return nil, ErrSpaceForbidden
		}
		valid = append(valid, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(valid) != len(clean) {
		return nil, ErrSpaceInvalid
	}
	return valid, nil
}

func (db *Database) SetThreadTags(ctx context.Context, userID, spaceID, rootID string, tagIDs []string) (*SpaceThread, error) {
	var out *SpaceThread
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		conversationID, _, err := threadRootTx(ctx, tx, spaceID, rootID)
		if err != nil {
			return err
		}
		if conversationID == "" {
			return ErrSpaceInvalid
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootID); err != nil {
			return err
		}
		var creatorID string
		_ = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by_user_id,'') FROM space_threads WHERE root_message_id=$1`, rootID).Scan(&creatorID)
		perms, err := messagePermissionsTx(ctx, tx, userID, spaceID, conversationID)
		if err != nil {
			return err
		}
		canManage := perms.Has(spaces.PermissionThreadsManage) || perms.Has(PermissionChannelsManage) || perms.Has(PermissionAdministrator)
		if userID != creatorID && !canManage {
			return ErrSpaceForbidden
		}
		valid, err := validateForumTagIDsTx(ctx, tx, userID, spaceID, conversationID, tagIDs)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_thread_tags WHERE root_message_id=$1`, rootID); err != nil {
			return err
		}
		for _, tagID := range valid {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_thread_tags(root_message_id,tag_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, rootID, tagID); err != nil {
				return err
			}
		}
		if err := recordThreadAwareEventTx(ctx, tx, spaceID, userID, rootID, "thread.updated", rootID, map[string]any{
			"conversation_id": conversationID,
			"thread_root_id":  rootID,
		}); err != nil {
			return err
		}
		loaded, err := loadSingleThreadTx(ctx, tx, userID, spaceID, rootID)
		if err != nil {
			return err
		}
		out = loaded
		return nil
	})
	return out, err
}

func (db *Database) ForumPosts(ctx context.Context, userID, spaceID, conversationID, sortBy, tagID, query string, includeClosed bool, limit int) ([]SpaceThread, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	orderClause := "st.last_reply_at DESC"
	switch sortBy {
	case "newest":
		orderClause = "m.created_at DESC"
	case "replies":
		orderClause = "reply_count DESC, st.last_reply_at DESC"
	}
	out := []SpaceThread{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := threadAccessTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		isAdmin := access.owner || access.base.Has(PermissionAdministrator)
		q := strings.TrimSpace(query)
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceMessageColumns+`,
			st.name,st.state,st.is_private,st.auto_close_hours,COALESCE(st.closed_by_user_id,''),st.closed_at,
			(SELECT count(*) FROM space_messages r WHERE r.thread_root_id=m.id) AS reply_count,
			st.last_reply_at,
			CASE WHEN f.user_id IS NULL THEN 0 ELSE (SELECT count(*) FROM space_messages r WHERE r.thread_root_id=m.id AND r.seq>f.read_message_seq AND r.sender_user_id<>$1) END AS unread_count,
			(f.user_id IS NOT NULL) AS following,
			COALESCE(tm.muted,false) AS muted
			FROM space_threads st
			JOIN space_messages m ON m.id=st.root_message_id
			LEFT JOIN users u ON u.id=m.sender_user_id
			LEFT JOIN read_positions f ON f.thread_root_id=st.root_message_id AND f.user_id=$1
			LEFT JOIN space_thread_members tm ON tm.root_message_id=st.root_message_id AND tm.user_id=$1
			WHERE st.space_id=$2 AND st.conversation_id=$3
			  AND ($4 OR st.state='open')
			  AND (NOT st.is_private OR $5 OR tm.user_id IS NOT NULL)
			  AND ($6='' OR EXISTS (SELECT 1 FROM space_thread_tags tt WHERE tt.root_message_id=st.root_message_id AND tt.tag_id=$6))
			  AND ($7='' OR st.name ILIKE '%'||$7||'%' OR m.content::text ILIKE '%'||$7||'%')
			ORDER BY `+orderClause+` LIMIT $8`, userID, spaceID, conversationID, includeClosed, isAdmin, strings.TrimSpace(tagID), q, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceThread
			var raw []byte
			var files string
			var last time.Time
			if err := rows.Scan(&item.Root.Seq, &item.Root.ID, &item.Root.SpaceID, &item.Root.ConversationID, &item.Root.SenderUserID, &item.Root.SenderKind, &item.Root.SystemKind, &item.Root.SenderName, &item.Root.SenderAvatarVersion, &item.Root.SenderAvatarDecoration, &raw, &files, &item.Root.EditedAt, &item.Root.CreatedAt, &item.Root.ReplyToMessageID, &item.Root.ThreadRootID, &item.Root.Silent, &item.Root.ReplyNotify,
				&item.Name, &item.State, &item.IsPrivate, &item.AutoCloseHours, &item.ClosedByUserID, &item.ClosedAt,
				&item.ReplyCount, &last, &item.UnreadCount, &item.Following, &item.Muted); err != nil {
				rows.Close()
				return err
			}
			if err := decodeScannedSpaceMessage(&item.Root, raw, files); err != nil {
				rows.Close()
				return err
			}
			item.LastReplyAt = last
			item.Root.ReplyCount, item.Root.LastReplyAt = item.ReplyCount, &last
			out = append(out, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		roots := make([]*SpaceMessage, len(out))
		for i := range out {
			roots[i] = &out[i].Root
		}
		if err := loadMessagesReferencesTx(ctx, tx, userID, roots...); err != nil {
			return err
		}
		return loadThreadTagsTx(ctx, tx, out)
	})
	return out, err
}
