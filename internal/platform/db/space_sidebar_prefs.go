package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
)

type UserSidebarSection struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Position        int      `json:"position"`
	ConversationIDs []string `json:"conversation_ids"`
	Collapsed       bool     `json:"collapsed,omitempty"`
}

type UserSpaceSidebarPrefs struct {
	Sections  []UserSidebarSection `json:"sections"`
	Favorites []string             `json:"favorites"`
	HideMuted bool                 `json:"hide_muted"`
}

func normalizeSidebarPrefs(in UserSpaceSidebarPrefs) (UserSpaceSidebarPrefs, error) {
	if len(in.Sections) > 50 || len(in.Favorites) > 200 {
		return UserSpaceSidebarPrefs{}, ErrSpaceInvalid
	}
	out := UserSpaceSidebarPrefs{
		Sections:  make([]UserSidebarSection, 0, len(in.Sections)),
		Favorites: make([]string, 0, len(in.Favorites)),
		HideMuted: in.HideMuted,
	}
	seenSection := map[string]bool{}
	seenConv := map[string]bool{}
	for idx, sec := range in.Sections {
		sec.ID = strings.TrimSpace(sec.ID)
		sec.Name = strings.TrimSpace(sec.Name)
		if sec.ID == "" || len(sec.ID) > 120 || sec.Name == "" || utf8.RuneCountInString(sec.Name) > 80 {
			return UserSpaceSidebarPrefs{}, ErrSpaceInvalid
		}
		if seenSection[sec.ID] {
			continue
		}
		seenSection[sec.ID] = true
		ids := make([]string, 0, len(sec.ConversationIDs))
		for _, cid := range sec.ConversationIDs {
			cid = strings.TrimSpace(cid)
			if cid == "" || len(cid) > 128 || seenConv[cid] {
				continue
			}
			seenConv[cid] = true
			ids = append(ids, cid)
		}
		out.Sections = append(out.Sections, UserSidebarSection{
			ID:              sec.ID,
			Name:            sec.Name,
			Position:        idx,
			ConversationIDs: ids,
			Collapsed:       sec.Collapsed,
		})
	}
	seenFav := map[string]bool{}
	for _, fav := range in.Favorites {
		fav = strings.TrimSpace(fav)
		if fav == "" || len(fav) > 128 || seenFav[fav] {
			continue
		}
		seenFav[fav] = true
		out.Favorites = append(out.Favorites, fav)
	}
	return out, nil
}

func (db *Database) UserSpaceSidebarPrefs(ctx context.Context, userID, spaceID string) (UserSpaceSidebarPrefs, error) {
	out := UserSpaceSidebarPrefs{Sections: []UserSidebarSection{}, Favorites: []string{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var sectionsRaw, favsRaw []byte
		err := tx.QueryRowContext(ctx, `SELECT sections,favorites,hide_muted FROM user_space_sidebar_prefs WHERE user_id=$1 AND space_id=$2`,
			userID, spaceID).Scan(&sectionsRaw, &favsRaw, &out.HideMuted)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(sectionsRaw) > 0 {
			_ = json.Unmarshal(sectionsRaw, &out.Sections)
		}
		if len(favsRaw) > 0 {
			_ = json.Unmarshal(favsRaw, &out.Favorites)
		}
		if out.Sections == nil {
			out.Sections = []UserSidebarSection{}
		}
		if out.Favorites == nil {
			out.Favorites = []string{}
		}
		return nil
	})
	return out, err
}

func (db *Database) SaveUserSpaceSidebarPrefs(ctx context.Context, userID, spaceID string, in UserSpaceSidebarPrefs) (UserSpaceSidebarPrefs, error) {
	clean, err := normalizeSidebarPrefs(in)
	if err != nil {
		return UserSpaceSidebarPrefs{}, err
	}
	sectionsJSON, err := json.Marshal(clean.Sections)
	if err != nil {
		return UserSpaceSidebarPrefs{}, err
	}
	favsJSON, err := json.Marshal(clean.Favorites)
	if err != nil {
		return UserSpaceSidebarPrefs{}, err
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_space_sidebar_prefs(user_id,space_id,sections,favorites,hide_muted,updated_at)
			VALUES($1,$2,$3,$4,$5,NOW())
			ON CONFLICT(user_id,space_id) DO UPDATE
			SET sections=excluded.sections,favorites=excluded.favorites,hide_muted=excluded.hide_muted,updated_at=NOW()`,
			userID, spaceID, sectionsJSON, favsJSON, clean.HideMuted); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "read.sidebar_prefs", spaceID, map[string]any{
			"space_id": spaceID,
			"prefs":    clean,
		})
		return err
	})
	return clean, err
}

// MarkSpaceChannelsRead marks a whole Space, one category, or a specific list of joined channels read.
func (db *Database) MarkSpaceChannelsRead(ctx context.Context, userID, spaceID, categoryID string, conversationIDs []string, includeGeneral bool) ([]string, error) {
	marked := []string{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if includeGeneral && access.base.Has(PermissionMessagesRead) {
			var maxGeneral int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM space_messages WHERE space_id=$1 AND conversation_id IS NULL`, spaceID).Scan(&maxGeneral); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE space_members SET read_message_seq=GREATEST(read_message_seq,$3) WHERE space_id=$1 AND user_id=$2`,
				spaceID, userID, maxGeneral); err != nil {
				return err
			}
			if err := recordReadMarkerTx(ctx, tx, spaceID, userID, "", "", maxGeneral, 0); err != nil {
				return err
			}
			marked = append(marked, "")
		}
		var rows *sql.Rows
		if len(conversationIDs) > 0 {
			rows, err = tx.QueryContext(ctx, `SELECT c.id FROM space_conversations c
				JOIN space_conversation_members cm ON cm.conversation_id=c.id AND cm.user_id=$2
				WHERE c.space_id=$1 AND c.id=ANY($3)`, spaceID, userID, pq.Array(uniqueSpaceIDs(conversationIDs)))
		} else if categoryID != "" {
			rows, err = tx.QueryContext(ctx, `SELECT c.id FROM space_conversations c
				JOIN space_conversation_members cm ON cm.conversation_id=c.id AND cm.user_id=$2
				WHERE c.space_id=$1 AND c.audience='space' AND c.category_id=$3`, spaceID, userID, categoryID)
		} else {
			rows, err = tx.QueryContext(ctx, `SELECT c.id FROM space_conversations c
				JOIN space_conversation_members cm ON cm.conversation_id=c.id AND cm.user_id=$2
				WHERE c.space_id=$1`, spaceID, userID)
		}
		if err != nil {
			return err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, convID := range ids {
			perms, _, err := channelPermissionsForTx(ctx, tx, access, convID)
			if err != nil || !perms.Has(PermissionMessagesRead) {
				continue
			}
			var maxSeq int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM space_messages WHERE conversation_id=$1`, convID).Scan(&maxSeq); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO read_positions(conversation_id,user_id,read_message_seq)
				VALUES($1,$2,$3) ON CONFLICT(user_id,place_id) DO UPDATE
				SET read_message_seq=GREATEST(read_positions.read_message_seq,excluded.read_message_seq),updated_at=NOW()`,
				convID, userID, maxSeq); err != nil {
				return err
			}
			if err := recordReadMarkerTx(ctx, tx, spaceID, userID, convID, "", 0, maxSeq); err != nil {
				return err
			}
			marked = append(marked, convID)
		}
		return nil
	})
	return marked, err
}
