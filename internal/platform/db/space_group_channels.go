package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

const maxGroupMembers = 24

func (db *Database) createSpaceGroup(ctx context.Context, userID, spaceID string, in NewSpaceChannel) (*SpaceConversation, error) {
	if kind := strings.TrimSpace(in.Kind); kind != "" && kind != ChannelKindText {
		return nil, ErrSpaceInvalid
	}
	if len(in.Overwrites) > 0 || strings.TrimSpace(in.PeerUserID) != "" {
		return nil, ErrSpaceInvalid
	}
	seen := map[string]bool{userID: true}
	memberIDs := []string{userID}
	for _, raw := range in.ParticipantUserIDs {
		id := strings.TrimSpace(raw)
		if id == "" || len(id) > 128 {
			return nil, ErrSpaceInvalid
		}
		if !seen[id] {
			seen[id] = true
			memberIDs = append(memberIDs, id)
		}
	}
	for _, ref := range normalizeSpaceActorRefs(in.Participants) {
		if !seen[ref.UserID] {
			seen[ref.UserID] = true
			memberIDs = append(memberIDs, ref.UserID)
		}
	}
	if len(memberIDs) < 2 || len(memberIDs) > maxGroupMembers {
		return nil, ErrSpaceInvalid
	}
	var title string
	if strings.TrimSpace(in.Title) != "" {
		var err error
		if title, err = normalizeConversationTitle(in.Title); err != nil {
			return nil, err
		}
	}
	var out *SpaceConversation
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionDirectStart) {
			return ErrSpaceForbidden
		}
		names := make([]string, 0, len(memberIDs))
		for _, memberID := range memberIDs {
			var displayName string
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(u.username,''),u.email) FROM space_members m JOIN users u ON u.id=m.user_id
				WHERE m.space_id=$1 AND m.user_id=$2 AND u.lifecycle_state='active'`, spaceID, memberID).Scan(&displayName)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceForbidden
			}
			if err != nil {
				return err
			}
			if memberID != userID && displayName != "" {
				names = append(names, displayName)
			}
		}
		if err := requireUnblockedGroupTx(ctx, tx, memberIDs); err != nil {
			return err
		}
		if title == "" {
			title = strings.Join(names, ", ")
			if r := []rune(title); len(r) > 80 {
				title = string(r[:80])
			}
			if strings.TrimSpace(title) == "" {
				title = "Group chat"
			}
		}
		id := "space_conversation_" + uuid.NewString()
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_conversations(id,space_id,title,created_by_user_id,visible_to_space,audience,kind)
			VALUES($1,$2,$3,$4,FALSE,'group','text')`, id, spaceID, title, userID); err != nil {
			return err
		}
		for _, memberID := range memberIDs {
			cat := ""
			if memberID == userID {
				cat = in.CategoryID
			}
			if err := addPrivateMemberTx(ctx, tx, spaceID, id, memberID, cat); err != nil {
				return err
			}
		}
		if err := recordPrivateConversationEventTx(ctx, tx, spaceID, userID, "conversation.created", id); err != nil {
			return err
		}
		out, err = viewedConversationTx(ctx, tx, access, spaceID, id)
		return err
	})
	return out, err
}
