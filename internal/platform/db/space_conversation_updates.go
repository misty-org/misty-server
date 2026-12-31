package db

import (
	"context"
	"database/sql"
	"errors"
)

func (db *Database) UpdateSpaceConversation(ctx context.Context, userID, spaceID, conversationID, title string) (*SpaceConversation, error) {
	return db.UpdateSpaceConversationDetails(ctx, userID, spaceID, conversationID, &title, nil)
}

func (db *Database) UpdateSpaceConversationDetails(ctx context.Context, userID, spaceID, conversationID string, titlePtr, topicPtr *string) (*SpaceConversation, error) {
	if titlePtr == nil && topicPtr == nil {
		return nil, ErrSpaceInvalid
	}
	var nextTitle, nextTopic string
	var err error
	if titlePtr != nil {
		nextTitle, err = normalizeConversationTitle(*titlePtr)
		if err != nil {
			return nil, err
		}
	}
	if topicPtr != nil {
		nextTopic, err = normalizeConversationTopic(*topicPtr)
		if err != nil {
			return nil, err
		}
	}
	out := &SpaceConversation{ID: conversationID, SpaceID: spaceID, VisibleToSpace: true}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		var createdByUserID, conversationKind, audience, curTitle, curTopic string
		if err := tx.QueryRowContext(ctx,
			`SELECT COALESCE(created_by_user_id,''),kind,audience,title,topic FROM space_conversations WHERE id=$1 AND space_id=$2 FOR UPDATE`,
			conversationID, spaceID,
		).Scan(&createdByUserID, &conversationKind, &audience, &curTitle, &curTopic); err != nil {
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
		if audience == ChannelAudienceGroup {
			if !permissions.Has(PermissionMessagesWrite) {
				return ErrSpaceForbidden
			}
		} else if !permissions.Has(PermissionChannelsManage) {
			return ErrSpaceForbidden
		}
		finalTitle := curTitle
		if titlePtr != nil {
			finalTitle = nextTitle
		}
		finalTopic := curTopic
		if topicPtr != nil {
			finalTopic = nextTopic
		}
		out.CreatedByUserID = createdByUserID
		out.Kind = conversationKind
		out.Audience = audience
		out.Title = finalTitle
		out.Topic = finalTopic
		if _, err := tx.ExecContext(ctx,
			`UPDATE space_conversations SET title=$1, topic=$2, updated_at=NOW() WHERE id=$3 AND space_id=$4`,
			finalTitle, finalTopic, conversationID, spaceID,
		); err != nil {
			return err
		}
		if titlePtr != nil && finalTitle != curTitle {
			if rolesApply(audience) {
				_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, userID, "renamed", usernameForSystemTx(ctx, tx, userID)+" renamed the channel to #"+finalTitle)
			} else if audience == ChannelAudienceGroup {
				_, _ = insertSystemMessageTx(ctx, tx, spaceID, conversationID, userID, "renamed", usernameForSystemTx(ctx, tx, userID)+" renamed the group to "+finalTitle)
			}
		}
		if !rolesApply(audience) {
			if err := recordPrivateConversationEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID); err != nil {
				return err
			}
			loaded, err := viewedConversationTx(ctx, tx, access, spaceID, conversationID)
			if err == nil {
				out = loaded
			}
			return err
		}
		if err := tx.QueryRowContext(ctx,
			`SELECT category_id, position, created_at, updated_at FROM space_conversations WHERE id=$1`, conversationID,
		).Scan(&out.CategoryID, &out.Position, &out.CreatedAt, &out.UpdatedAt); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "conversation.updated", conversationID,
			map[string]any{"conversation_id": conversationID, "title": finalTitle, "topic": finalTopic},
		); err != nil {
			return err
		}
		if err := loadParticipantsTx(ctx, tx, access.space, out); err != nil {
			return err
		}
		if out.Kind == ChannelKindVoice {
			out.Joined = true
		} else {
			for _, p := range out.Participants {
				if p.UserID == userID {
					out.Joined = true
					break
				}
			}
		}
		if err := fillConversationAccessTx(ctx, tx, access, out); err != nil {
			return err
		}
		return nil
	})
	return out, err
}

func (db *Database) SpaceConversationMessages(ctx context.Context, userID, spaceID, conversationID string, before int64, limit int) ([]SpaceMessage, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	items := []SpaceMessage{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceConversationMemberTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE m.space_id=$1 AND m.conversation_id=$2 AND m.thread_root_id IS NULL
			  AND NOT EXISTS (SELECT 1 FROM space_threads st WHERE st.root_message_id=m.id AND st.is_private)
			  AND ($3=0 OR m.seq<$3) ORDER BY m.seq DESC LIMIT $4`, spaceID, conversationID, before, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceMessage
			if err := scanSpaceMessage(rows, &item); err != nil {
				rows.Close()
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := loadMessageListTx(ctx, tx, items, userID); err != nil {
			return err
		}
		return loadThreadSummariesTx(ctx, tx, items)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	return items, err
}
