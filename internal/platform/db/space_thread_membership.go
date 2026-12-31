package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/spaces"
)

func (db *Database) SetThreadFollow(ctx context.Context, userID, spaceID, rootID string, following bool) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		conversationID, rootSeq, err := threadRootTx(ctx, tx, spaceID, rootID)
		if err != nil {
			return err
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootID); err != nil {
			return err
		}
		if following {
			var maxSeq int64
			_ = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),$2) FROM space_messages WHERE thread_root_id=$1`, rootID, rootSeq).Scan(&maxSeq)
			_, err := tx.ExecContext(ctx, `INSERT INTO read_positions(user_id,thread_root_id,read_message_seq) VALUES($1,$2,$3)
				ON CONFLICT(user_id,place_id) DO NOTHING`, userID, rootID, maxSeq)
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM read_positions WHERE user_id=$1 AND thread_root_id=$2`, userID, rootID)
		return err
	})
}

func (db *Database) SetThreadMuted(ctx context.Context, userID, spaceID, rootID string, muted bool) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		conversationID, _, err := threadRootTx(ctx, tx, spaceID, rootID)
		if err != nil {
			return err
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO space_thread_members(root_message_id,user_id,muted)
			VALUES($1,$2,$3) ON CONFLICT(root_message_id,user_id) DO UPDATE SET muted=excluded.muted`,
			rootID, userID, muted)
		return err
	})
}

func (db *Database) AddPrivateThreadMembers(ctx context.Context, actorID, spaceID, rootID string, userIDs []string) ([]string, error) {
	targets := uniqueSpaceIDs(userIDs)
	if len(targets) == 0 {
		return nil, ErrSpaceInvalid
	}
	added := []string{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		conversationID, _, err := threadRootTx(ctx, tx, spaceID, rootID)
		if err != nil {
			return err
		}
		if err := canViewThreadTx(ctx, tx, actorID, spaceID, conversationID, rootID); err != nil {
			return err
		}
		var isPrivate bool
		if err := tx.QueryRowContext(ctx, `SELECT is_private FROM space_threads WHERE root_message_id=$1`, rootID).Scan(&isPrivate); err != nil {
			return err
		}
		if !isPrivate {
			return ErrSpaceInvalid
		}
		for _, targetID := range targets {
			if err := threadAccessTx(ctx, tx, targetID, spaceID, conversationID); err != nil {
				continue
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO space_thread_members(root_message_id,user_id,added_by_user_id)
				VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, rootID, targetID, actorID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				added = append(added, targetID)
				_ = followThreadTx(ctx, tx, targetID, rootID, 0)
			}
		}
		if len(added) > 0 {
			_ = recordThreadAwareEventTx(ctx, tx, spaceID, actorID, rootID, "thread.updated", rootID, map[string]any{
				"conversation_id": conversationID,
				"thread_root_id":  rootID,
			})
		}
		return nil
	})
	return added, err
}

func (db *Database) RemovePrivateThreadMember(ctx context.Context, actorID, spaceID, rootID, targetID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		conversationID, _, err := threadRootTx(ctx, tx, spaceID, rootID)
		if err != nil {
			return err
		}
		if err := canViewThreadTx(ctx, tx, actorID, spaceID, conversationID, rootID); err != nil {
			return err
		}
		if actorID != targetID {
			perms, err := messagePermissionsTx(ctx, tx, actorID, spaceID, conversationID)
			if err != nil {
				return err
			}
			var creatorID string
			_ = tx.QueryRowContext(ctx, `SELECT COALESCE(created_by_user_id,'') FROM space_threads WHERE root_message_id=$1`, rootID).Scan(&creatorID)
			if actorID != creatorID && !perms.Has(spaces.PermissionThreadsManage) && !perms.Has(PermissionMessagesManage) {
				return ErrSpaceForbidden
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_thread_members WHERE root_message_id=$1 AND user_id=$2`, rootID, targetID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM read_positions WHERE thread_root_id=$1 AND user_id=$2`, rootID, targetID); err != nil {
			return err
		}
		_ = recordThreadAwareEventTx(ctx, tx, spaceID, actorID, rootID, "thread.updated", rootID, map[string]any{
			"conversation_id": conversationID,
			"thread_root_id":  rootID,
		})
		_, _ = recordSpaceEventTx(ctx, tx, spaceID, actorID, "thread.updated", rootID, map[string]any{
			"conversation_id": conversationID,
			"thread_root_id":  rootID,
			"viewer_user_id":  targetID,
		})
		return nil
	})
}

func (db *Database) CloseInactiveThreads(ctx context.Context) (int, error) {
	closed := 0
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE space_threads
			SET state='closed',closed_at=NOW(),updated_at=NOW()
			WHERE state='open' AND auto_close_hours>0
			  AND last_reply_at < NOW() - make_interval(hours => auto_close_hours)`)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		closed = int(n)
		return nil
	})
	return closed, err
}

func (db *Database) SpaceThreadByRoot(ctx context.Context, userID, spaceID, rootID string) (*SpaceThread, error) {
	var out *SpaceThread
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		conversationID, _, err := threadRootTx(ctx, tx, spaceID, rootID)
		if err != nil {
			return err
		}
		if err := canViewThreadTx(ctx, tx, userID, spaceID, conversationID, rootID); err != nil {
			return err
		}
		loaded, err := loadSingleThreadTx(ctx, tx, userID, spaceID, rootID)
		if err != nil {
			return err
		}
		out = loaded
		tmp := []SpaceThread{*out}
		if err := loadThreadTagsTx(ctx, tx, tmp); err != nil {
			return err
		}
		out.TagIDs = tmp[0].TagIDs
		return nil
	})
	return out, err
}

func loadSingleThreadTx(ctx context.Context, tx *sql.Tx, userID, spaceID, rootID string) (*SpaceThread, error) {
	var item SpaceThread
	var raw []byte
	var files string
	var last time.Time
	err := tx.QueryRowContext(ctx, `SELECT `+spaceMessageColumns+`,
		COALESCE(st.name,''),COALESCE(st.state,'open'),COALESCE(st.is_private,false),COALESCE(st.auto_close_hours,168),
		COALESCE(st.closed_by_user_id,''),st.closed_at,
		(SELECT count(*) FROM space_messages r WHERE r.thread_root_id=m.id),
		COALESCE(st.last_reply_at,m.created_at),
		COALESCE((SELECT count(*) FROM space_messages r WHERE r.thread_root_id=m.id AND r.seq>COALESCE(f.read_message_seq,0) AND r.sender_user_id<>$1),0),
		(f.user_id IS NOT NULL),
		COALESCE(tm.muted,false)
		FROM space_messages m
		LEFT JOIN users u ON u.id=m.sender_user_id
		LEFT JOIN space_threads st ON st.root_message_id=m.id
		LEFT JOIN read_positions f ON f.thread_root_id=m.id AND f.user_id=$1
		LEFT JOIN space_thread_members tm ON tm.root_message_id=m.id AND tm.user_id=$1
		WHERE m.id=$2 AND m.space_id=$3`, userID, rootID, spaceID).
		Scan(&item.Root.Seq, &item.Root.ID, &item.Root.SpaceID, &item.Root.ConversationID, &item.Root.SenderUserID, &item.Root.SenderKind, &item.Root.SystemKind, &item.Root.SenderName, &item.Root.SenderAvatarVersion, &item.Root.SenderAvatarDecoration, &raw, &files, &item.Root.EditedAt, &item.Root.CreatedAt, &item.Root.ReplyToMessageID, &item.Root.ThreadRootID, &item.Root.Silent, &item.Root.ReplyNotify,
			&item.Name, &item.State, &item.IsPrivate, &item.AutoCloseHours, &item.ClosedByUserID, &item.ClosedAt,
			&item.ReplyCount, &last, &item.UnreadCount, &item.Following, &item.Muted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := decodeScannedSpaceMessage(&item.Root, raw, files); err != nil {
		return nil, err
	}
	if item.Name == "" {
		item.Name = deriveThreadName(item.Root.Content)
	}
	item.LastReplyAt = last
	item.Root.ReplyCount, item.Root.LastReplyAt = item.ReplyCount, &last
	if err := loadSpaceMessageReferencesTx(ctx, tx, &item.Root, userID); err != nil {
		return nil, err
	}
	if item.IsPrivate {
		item.MemberUserIDs, _ = idsTx(ctx, tx, `SELECT user_id FROM space_thread_members WHERE root_message_id=$1`, rootID)
	}
	item.TagIDs, _ = idsTx(ctx, tx, `SELECT tag_id FROM space_thread_tags WHERE root_message_id=$1`, rootID)
	return &item, nil
}

func (db *Database) ChannelThreads(ctx context.Context, userID, spaceID, conversationID string, includeClosed bool, limit int) ([]SpaceThread, error) {
	if limit < 1 || limit > 100 {
		limit = 50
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
			WHERE st.space_id=$2 AND COALESCE(st.conversation_id,'')=$3
			  AND ($4 OR st.state='open')
			  AND (NOT st.is_private OR $5 OR tm.user_id IS NOT NULL)
			ORDER BY st.last_reply_at DESC LIMIT $6`, userID, spaceID, conversationID, includeClosed, isAdmin, limit)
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
		privateIDs := []string{}
		for _, t := range out {
			if t.IsPrivate {
				privateIDs = append(privateIDs, t.Root.ID)
			}
		}
		if len(privateIDs) > 0 {
			mRows, err := tx.QueryContext(ctx, `SELECT root_message_id,user_id FROM space_thread_members WHERE root_message_id=ANY($1)`, pq.Array(privateIDs))
			if err != nil {
				return err
			}
			defer mRows.Close()
			byThread := map[string][]string{}
			for mRows.Next() {
				var tid, uid string
				if err := mRows.Scan(&tid, &uid); err == nil {
					byThread[tid] = append(byThread[tid], uid)
				}
			}
			for i := range out {
				if out[i].IsPrivate {
					out[i].MemberUserIDs = byThread[out[i].Root.ID]
				}
			}
		}
		if err := loadThreadTagsTx(ctx, tx, out); err != nil {
			return err
		}
		return nil
	})
	return out, err
}
