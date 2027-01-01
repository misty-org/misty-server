package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type SpaceChannelCategory struct {
	ID         string                       `json:"id"`
	SpaceID    string                       `json:"space_id"`
	Name       string                       `json:"name"`
	Default    bool                         `json:"default"`
	Position   int                          `json:"position"`
	Overwrites []SpaceConversationOverwrite `json:"overwrites,omitempty"`
	CreatedAt  time.Time                    `json:"created_at"`
	UpdatedAt  time.Time                    `json:"updated_at"`
}

func normalizeChannelCategoryName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return "", ErrSpaceInvalid
	}
	return name, nil
}

func requireSpaceChannelCategoryTx(ctx context.Context, tx *sql.Tx, spaceID, categoryID string) error {
	if categoryID == "" {
		return nil
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_channel_categories WHERE id=$1 AND space_id=$2)`,
		categoryID, spaceID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrSpaceInvalid
	}
	return nil
}

func defaultChannelCategoryTx(ctx context.Context, tx *sql.Tx, spaceID string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM space_channel_categories WHERE space_id=$1 AND is_default`, spaceID).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return id, err
	}
	id = "space_category_" + uuid.NewString()
	_, err = tx.ExecContext(ctx, `INSERT INTO space_channel_categories(id,space_id,name,position,is_default)
		VALUES($1,$2,'Channels',(SELECT COALESCE(min(position)-1,0) FROM space_channel_categories WHERE space_id=$2),true)`,
		id, spaceID)
	return id, err
}

func lockChannelLayoutTx(ctx context.Context, tx *sql.Tx, spaceID string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:channel-layout:"+spaceID)
	return err
}

func recordChannelCategoryEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, eventType, categoryID string) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, eventType, categoryID, map[string]any{"category_id": categoryID})
	return err
}

func spaceChannelCategoriesTx(ctx context.Context, tx *sql.Tx, spaceID string) ([]SpaceChannelCategory, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,space_id,name,is_default,position,created_at,updated_at
		FROM space_channel_categories WHERE space_id=$1 ORDER BY position,created_at,id`, spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SpaceChannelCategory{}
	for rows.Next() {
		var item SpaceChannelCategory
		if err := rows.Scan(&item.ID, &item.SpaceID, &item.Name, &item.Default, &item.Position, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	overwrites, err := loadCategoryOverwritesTx(ctx, tx, spaceID)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Overwrites = overwrites[items[i].ID]
		if items[i].Overwrites == nil {
			items[i].Overwrites = []SpaceConversationOverwrite{}
		}
	}
	return items, nil
}

func loadSpaceChannelCategoryTx(ctx context.Context, tx *sql.Tx, spaceID, categoryID string) (*SpaceChannelCategory, error) {
	out := &SpaceChannelCategory{}
	err := tx.QueryRowContext(ctx, `SELECT id,space_id,name,is_default,position,created_at,updated_at
		FROM space_channel_categories WHERE id=$1 AND space_id=$2`, categoryID, spaceID).
		Scan(&out.ID, &out.SpaceID, &out.Name, &out.Default, &out.Position, &out.CreatedAt, &out.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return out, err
}

func (db *Database) SpaceChannelCategories(ctx context.Context, userID, spaceID string) ([]SpaceChannelCategory, error) {
	var items []SpaceChannelCategory
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var err error
		items, err = spaceChannelCategoriesTx(ctx, tx, spaceID)
		return err
	})
	return items, err
}

func (db *Database) CreateSpaceChannelCategory(ctx context.Context, userID, spaceID, name string) (*SpaceChannelCategory, error) {
	name, err := normalizeChannelCategoryName(name)
	if err != nil {
		return nil, err
	}
	out := &SpaceChannelCategory{ID: "space_category_" + uuid.NewString(), SpaceID: spaceID, Name: name}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, PermissionChannelsManage); err != nil {
			return err
		}
		if err := lockChannelLayoutTx(ctx, tx, spaceID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_channel_categories(id,space_id,name,position)
			VALUES($1,$2,$3,(SELECT COALESCE(max(position)+1,0) FROM space_channel_categories WHERE space_id=$2))
			RETURNING position,created_at,updated_at`, out.ID, spaceID, name).
			Scan(&out.Position, &out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		return recordChannelCategoryEventTx(ctx, tx, spaceID, userID, "channel_category.created", out.ID)
	})
	return out, err
}

type SpaceChannelCategoryChange struct {
	Name    *string
	AfterID *string
}

func (db *Database) UpdateSpaceChannelCategory(ctx context.Context, userID, spaceID, categoryID string, change SpaceChannelCategoryChange) (*SpaceChannelCategory, error) {
	var name string
	if change.Name != nil {
		normalized, err := normalizeChannelCategoryName(*change.Name)
		if err != nil {
			return nil, err
		}
		name = normalized
	}
	var out *SpaceChannelCategory
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, PermissionChannelsManage); err != nil {
			return err
		}
		if err := lockChannelLayoutTx(ctx, tx, spaceID); err != nil {
			return err
		}
		if _, err := loadSpaceChannelCategoryTx(ctx, tx, spaceID, categoryID); err != nil {
			return err
		}
		if change.Name != nil {
			if _, err := tx.ExecContext(ctx, `UPDATE space_channel_categories SET name=$1,updated_at=NOW() WHERE id=$2 AND space_id=$3`,
				name, categoryID, spaceID); err != nil {
				return err
			}
		}
		if change.AfterID != nil {
			categories, err := spaceChannelCategoriesTx(ctx, tx, spaceID)
			if err != nil {
				return err
			}
			ids := make([]string, 0, len(categories))
			for _, category := range categories {
				ids = append(ids, category.ID)
			}
			ordered, ok := placeAfter(ids, categoryID, *change.AfterID)
			if !ok {
				return ErrSpaceInvalid
			}
			for position, id := range ordered {
				if _, err := tx.ExecContext(ctx, `UPDATE space_channel_categories SET position=$1,updated_at=NOW()
					WHERE id=$2 AND space_id=$3 AND position<>$1`, position, id, spaceID); err != nil {
					return err
				}
			}
		}
		loaded, err := loadSpaceChannelCategoryTx(ctx, tx, spaceID, categoryID)
		if err != nil {
			return err
		}
		out = loaded
		return recordChannelCategoryEventTx(ctx, tx, spaceID, userID, "channel_category.updated", categoryID)
	})
	return out, err
}

func (db *Database) DeleteSpaceChannelCategory(ctx context.Context, userID, spaceID, categoryID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, PermissionChannelsManage); err != nil {
			return err
		}
		if err := lockChannelLayoutTx(ctx, tx, spaceID); err != nil {
			return err
		}
		category, err := loadSpaceChannelCategoryTx(ctx, tx, spaceID, categoryID)
		if err != nil {
			return err
		}
		if category.Default {
			return ErrSpaceForbidden
		}
		home, err := defaultChannelCategoryTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		readers, err := channelReadersTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversations c SET category_id=$3,position=moved.n
			FROM (SELECT id,(SELECT COALESCE(max(position)+1,0) FROM space_conversations
			        WHERE space_id=$1 AND category_id=$3)
			        + (row_number() OVER (ORDER BY position,created_at,id))::integer - 1 AS n
			      FROM space_conversations WHERE space_id=$1 AND category_id=$2) moved
			WHERE c.id=moved.id`, spaceID, categoryID, home); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversation_members cm SET category_id=$3,position=moved.n
			FROM (SELECT m.conversation_id,m.user_id,(SELECT COALESCE(max(x.position)+1,0) FROM space_conversation_members x
			        JOIN space_conversations xc ON xc.id=x.conversation_id
			        WHERE xc.space_id=$1 AND x.user_id=m.user_id AND x.category_id=$3)
			        + (row_number() OVER (PARTITION BY m.user_id ORDER BY m.position,m.conversation_id))::integer - 1 AS n
			      FROM space_conversation_members m JOIN space_conversations c ON c.id=m.conversation_id
			      WHERE c.space_id=$1 AND m.category_id=$2) moved
			WHERE cm.conversation_id=moved.conversation_id AND cm.user_id=moved.user_id`, spaceID, categoryID, home); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_channel_categories WHERE id=$1 AND space_id=$2`, categoryID, spaceID); err != nil {
			return err
		}
		if err := recordChannelCategoryEventTx(ctx, tx, spaceID, userID, "channel_category.deleted", categoryID); err != nil {
			return err
		}
		return announceChannelAccessTx(ctx, tx, spaceID, userID, readers, "")
	})
}

func (db *Database) PlaceSpaceChannel(ctx context.Context, userID, spaceID, conversationID, categoryID, afterID string) (*SpaceConversation, error) {
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if err := lockChannelLayoutTx(ctx, tx, spaceID); err != nil {
			return err
		}
		var audience string
		if err := tx.QueryRowContext(ctx, `SELECT audience FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			conversationID, spaceID).Scan(&audience); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceNotFound
			}
			return err
		}
		permissions, _, err := channelPermissionsForTx(ctx, tx, access, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) {
			return ErrSpaceNotFound
		}
		if !rolesApply(audience) {
			out, err = placePrivateChannelTx(ctx, tx, access, spaceID, conversationID, categoryID, afterID)
			return err
		}
		if !permissions.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		if categoryID, err = channelCategoryOrDefaultTx(ctx, tx, spaceID, categoryID); err != nil {
			return err
		}
		ids, err := idsTx(ctx, tx, `SELECT id FROM space_conversations
			WHERE space_id=$1 AND audience='space' AND category_id IS NOT DISTINCT FROM NULLIF($2,'') AND id<>$3
			ORDER BY position,created_at,id`, spaceID, categoryID, conversationID)
		if err != nil {
			return err
		}
		ordered, ok := placeAfter(append(ids, conversationID), conversationID, afterID)
		if !ok {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET category_id=NULLIF($1,'') WHERE id=$2 AND space_id=$3`,
			categoryID, conversationID, spaceID); err != nil {
			return err
		}
		for position, id := range ordered {
			if _, err := tx.ExecContext(ctx, `UPDATE space_conversations SET position=$1
				WHERE id=$2 AND space_id=$3 AND position<>$1`, position, id, spaceID); err != nil {
				return err
			}
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID,
			map[string]any{"conversation_id": conversationID, "placed": true}); err != nil {
			return err
		}
		if err := announceChannelAccessTx(ctx, tx, spaceID, userID, access.space.readers(), ""); err != nil {
			return err
		}
		if access, err = memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if out, err = loadSpaceConversationTx(ctx, tx, spaceID, conversationID); err != nil {
			return err
		}
		return fillConversationAccessTx(ctx, tx, access, out)
	})
	return out, err
}

func placePrivateChannelTx(ctx context.Context, tx *sql.Tx, access *memberAccess, spaceID, conversationID, categoryID, afterID string) (*SpaceConversation, error) {
	categoryID, err := channelCategoryOrDefaultTx(ctx, tx, spaceID, categoryID)
	if err != nil {
		return nil, err
	}
	ids, err := idsTx(ctx, tx, `SELECT cm.conversation_id FROM space_conversation_members cm
		JOIN space_conversations c ON c.id=cm.conversation_id
		WHERE c.space_id=$1 AND cm.user_id=$2 AND c.audience<>'space' AND cm.category_id IS NOT DISTINCT FROM NULLIF($3,'')
		  AND cm.conversation_id<>$4
		ORDER BY cm.position,c.created_at,c.id`, spaceID, access.userID, categoryID, conversationID)
	if err != nil {
		return nil, err
	}
	ordered, ok := placeAfter(append(ids, conversationID), conversationID, afterID)
	if !ok {
		return nil, ErrSpaceInvalid
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_conversation_members SET category_id=NULLIF($1,'') WHERE conversation_id=$2 AND user_id=$3`,
		categoryID, conversationID, access.userID); err != nil {
		return nil, err
	}
	for position, id := range ordered {
		if _, err := tx.ExecContext(ctx, `UPDATE space_conversation_members SET position=$1
			WHERE conversation_id=$2 AND user_id=$3 AND position<>$1`, position, id, access.userID); err != nil {
			return nil, err
		}
	}
	if err := recordViewerConversationEventTx(ctx, tx, spaceID, access.userID, "conversation.updated", conversationID, access.userID); err != nil {
		return nil, err
	}
	return viewedConversationTx(ctx, tx, access, spaceID, conversationID)
}

func placeAfter(ids []string, moving, afterID string) ([]string, bool) {
	rest := make([]string, 0, len(ids))
	found := false
	for _, id := range ids {
		if id == moving {
			found = true
			continue
		}
		rest = append(rest, id)
	}
	if !found || afterID == moving {
		return nil, false
	}
	if afterID == "" {
		return append([]string{moving}, rest...), true
	}
	for index, id := range rest {
		if id == afterID {
			out := make([]string, 0, len(ids))
			out = append(out, rest[:index+1]...)
			out = append(out, moving)
			return append(out, rest[index+1:]...), true
		}
	}
	return nil, false
}
