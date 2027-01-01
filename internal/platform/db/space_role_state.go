package db

import (
	"context"
	"database/sql"
	"sort"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/spaces"
)

func lockSpaceRolesTx(ctx context.Context, tx *sql.Tx, spaceID string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "spaces:roles:"+spaceID)
	return err
}

func ensureEveryoneRoleTx(ctx context.Context, tx *sql.Tx, spaceID string) error {
	if err := lockSpaceRolesTx(ctx, tx, spaceID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `WITH everyone AS (INSERT INTO space_roles(space_id,name,position,is_default)
			SELECT $1::text,$2::text,0,TRUE WHERE NOT EXISTS(SELECT 1 FROM space_roles WHERE space_id=$1 AND is_default) RETURNING space_id,id)
		INSERT INTO permit_rules(space_id,role_id,allow) SELECT space_id,id,$3::text[] FROM everyone`,
		spaceID, spaces.DefaultRoleName, pq.Array(spaces.DefaultEveryonePermissions()))
	return err
}

func announceChannelAccessTx(ctx context.Context, tx *sql.Tx, spaceID, actorID string, before map[string]map[string]bool, announced string) error {
	after, err := channelReadersTx(ctx, tx, spaceID)
	if err != nil {
		return err
	}
	conversationIDs := make([]string, 0, len(after))
	for conversationID := range after {
		conversationIDs = append(conversationIDs, conversationID)
	}
	sort.Strings(conversationIDs)
	for _, conversationID := range conversationIDs {
		readers, previous := after[conversationID], before[conversationID]
		for _, userID := range sortedKeys(previous) {
			if readers[userID] {
				continue
			}
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "conversation.removed", conversationID,
				map[string]any{"id": conversationID, "user_id": userID}); err != nil {
				return err
			}
		}
		gained := false
		for userID := range readers {
			gained = gained || !previous[userID]
		}
		if gained && conversationID != announced {
			if err := recordConversationUpdatedTx(ctx, tx, spaceID, actorID, conversationID); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
