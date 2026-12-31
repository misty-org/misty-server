package db

import (
	"context"
	"database/sql"
	"errors"
)

func (db *Database) SpaceMessagesAround(ctx context.Context, userID, spaceID, messageID string, each int) ([]SpaceMessage, error) {
	if each < 1 || each > 20 {
		each = 8
	}
	items := []SpaceMessage{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var seq int64
		var conversationID, threadRootID string
		err := tx.QueryRowContext(ctx, `SELECT seq,COALESCE(conversation_id,''),COALESCE(thread_root_id,'') FROM space_messages WHERE id=$1 AND space_id=$2`, messageID, spaceID).Scan(&seq, &conversationID, &threadRootID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if err := threadAccessTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		checkRoot := threadRootID
		if checkRoot == "" {
			checkRoot = messageID
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, checkRoot); err != nil {
			return err
		}
		read := func(query string, limit int) ([]SpaceMessage, error) {
			extraFilter := ""
			if threadRootID == "" {
				extraFilter = ` AND NOT EXISTS (SELECT 1 FROM space_threads st WHERE st.root_message_id=m.id AND st.is_private)`
			}
			rows, err := tx.QueryContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m
				LEFT JOIN users u ON u.id=m.sender_user_id
				WHERE m.space_id=$1 AND COALESCE(m.conversation_id,'')=$2 AND COALESCE(m.thread_root_id,'')=$3`+extraFilter+` AND `+query+` LIMIT $5`,
				spaceID, conversationID, threadRootID, seq, limit)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			found := []SpaceMessage{}
			for rows.Next() {
				var item SpaceMessage
				if err := scanSpaceMessage(rows, &item); err != nil {
					return nil, err
				}
				found = append(found, item)
			}
			return found, rows.Err()
		}
		before, err := read(`m.seq<=$4 ORDER BY m.seq DESC`, each+1)
		if err != nil {
			return err
		}
		after, err := read(`m.seq>$4 ORDER BY m.seq ASC`, each)
		if err != nil {
			return err
		}
		for index := len(before) - 1; index >= 0; index-- {
			items = append(items, before[index])
		}
		items = append(items, after...)
		return loadMessageListTx(ctx, tx, items, userID)
	})
	return items, err
}
