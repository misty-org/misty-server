package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type SpaceBan struct {
	SpaceID        string    `json:"space_id"`
	UserID         string    `json:"user_id"`
	Username       string    `json:"username"`
	AvatarVersion  int64     `json:"avatar_version"`
	BannedByUserID string    `json:"banned_by_user_id,omitempty"`
	BannedByName   string    `json:"banned_by_name,omitempty"`
	Reason         string    `json:"reason"`
	CreatedAt      time.Time `json:"created_at"`
}

func isSpaceBannedTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) (bool, error) {
	if spaceID == "" || userID == "" {
		return false, nil
	}
	var banned bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_bans WHERE space_id=$1 AND user_id=$2)`, spaceID, userID).Scan(&banned)
	return banned, err
}

func (db *Database) SpaceBans(ctx context.Context, actorID, spaceID string) ([]SpaceBan, error) {
	out := []SpaceBan{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(PermissionMembersBan) {
			return ErrSpaceForbidden
		}
		rows, err := tx.QueryContext(ctx, `SELECT b.space_id,b.user_id,u.username,u.avatar_version,
			COALESCE(b.banned_by_user_id,''),COALESCE(actor.username,''),b.reason,b.created_at
			FROM space_bans b
			JOIN users u ON u.id=b.user_id
			LEFT JOIN users actor ON actor.id=b.banned_by_user_id
			WHERE b.space_id=$1
			ORDER BY b.created_at DESC`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceBan
			if err := rows.Scan(&item.SpaceID, &item.UserID, &item.Username, &item.AvatarVersion,
				&item.BannedByUserID, &item.BannedByName, &item.Reason, &item.CreatedAt); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) BanSpaceMember(ctx context.Context, actorID, spaceID, targetUserID, reason string, deleteMessageHours int) (*SpaceBan, int, error) {
	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) > 500 {
		return nil, 0, ErrSpaceInvalid
	}
	if deleteMessageHours != 0 && deleteMessageHours != 1 && deleteMessageHours != 24 && deleteMessageHours != 168 {
		return nil, 0, ErrSpaceInvalid
	}
	if actorID == targetUserID || strings.TrimSpace(targetUserID) == "" {
		return nil, 0, ErrSpaceInvalid
	}
	var ban *SpaceBan
	deletedMessages := 0
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(PermissionMembersBan) {
			return ErrSpaceForbidden
		}
		var spaceOwnerID string
		if err := tx.QueryRowContext(ctx, `SELECT owner_user_id FROM spaces WHERE id=$1`, spaceID).Scan(&spaceOwnerID); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		} else if err != nil {
			return err
		}
		if targetUserID == spaceOwnerID {
			return ErrSpaceForbidden
		}
		// Verify target user exists
		var targetName string
		var targetAvatar int64
		if err := tx.QueryRowContext(ctx, `SELECT username,avatar_version FROM users WHERE id=$1`, targetUserID).Scan(&targetName, &targetAvatar); errors.Is(err, sql.ErrNoRows) {
			return ErrUserNotFound
		} else if err != nil {
			return err
		}

		// If target is currently a member, enforce role hierarchy and remove membership cleanly.
		var isMember bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`, spaceID, targetUserID).Scan(&isMember); err != nil {
			return err
		}
		if isMember {
			if err := outrankedMemberTx(ctx, tx, access, actorID, spaceID, targetUserID); err != nil {
				return err
			}
			if err := dropMemberPrivateChannelsTx(ctx, tx, spaceID, targetUserID, actorID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_conversation_members cm USING space_conversations c WHERE cm.conversation_id=c.id AND c.space_id=$1 AND cm.user_id=$2`, spaceID, targetUserID); err != nil {
				return err
			}
			if err := notifySharedBuildChatsOnMemberDepartureTx(ctx, tx, spaceID, targetUserID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM space_members WHERE space_id=$1 AND user_id=$2 AND role='member'`, spaceID, targetUserID); err != nil {
				return err
			}
			if err := MarkSpaceMemoryFilesDepartedTx(ctx, tx, spaceID, targetUserID); err != nil {
				return err
			}
			if err := archiveSpaceWorkspacesTx(ctx, tx, spaceID, targetUserID); err != nil {
				return err
			}
		}

		// Upsert ban record.
		var createdAt time.Time
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_bans(space_id,user_id,banned_by_user_id,reason)
			VALUES($1,$2,$3,$4)
			ON CONFLICT (space_id,user_id) DO UPDATE SET banned_by_user_id=EXCLUDED.banned_by_user_id,reason=EXCLUDED.reason,created_at=NOW()
			RETURNING created_at`, spaceID, targetUserID, actorID, reason).Scan(&createdAt); err != nil {
			return err
		}
		// Revoke any pending invitations and remove join requests for the banned user.
		if _, err := tx.ExecContext(ctx, `UPDATE space_invitations SET revoked_at=NOW()
			WHERE space_id=$1 AND (invited_user_id=$2 OR lower(invited_email)=(SELECT lower(email) FROM users WHERE id=$2))
			  AND revoked_at IS NULL AND consumed_at IS NULL`, spaceID, targetUserID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_join_requests WHERE space_id=$1 AND user_id=$2`, spaceID, targetUserID); err != nil {
			return err
		}

		// Optional: delete target's recent messages in Space channels (never DMs or groups).
		if deleteMessageHours > 0 {
			cutoff := time.Now().UTC().Add(-time.Duration(deleteMessageHours) * time.Hour)
			rows, err := tx.QueryContext(ctx, `SELECT m.id,COALESCE(m.conversation_id,''),COALESCE(m.thread_root_id,'')
				FROM space_messages m
				LEFT JOIN space_conversations c ON c.id=m.conversation_id
				WHERE m.space_id=$1 AND m.sender_user_id=$2 AND m.created_at>=$3
				  AND (m.conversation_id IS NULL OR c.audience='space')
				ORDER BY m.created_at DESC
				LIMIT 500`, spaceID, targetUserID, cutoff)
			if err != nil {
				return err
			}
			type victim struct {
				id           string
				convID       string
				threadRootID string
			}
			victims := []victim{}
			for rows.Next() {
				var v victim
				if err := rows.Scan(&v.id, &v.convID, &v.threadRootID); err != nil {
					rows.Close()
					return err
				}
				victims = append(victims, v)
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if len(victims) > 0 {
				allIDs := make([]string, 0, len(victims))
				seen := map[string]bool{}
				for _, v := range victims {
					if !seen[v.id] {
						seen[v.id] = true
						allIDs = append(allIDs, v.id)
					}
					if v.threadRootID == "" {
						replies, err := threadReplyIDsTx(ctx, tx, spaceID, v.id)
						if err != nil {
							return err
						}
						for _, rID := range replies {
							if !seen[rID] {
								seen[rID] = true
								allIDs = append(allIDs, rID)
							}
						}
					}
				}
				if err := cleanupSpaceMessagesTx(ctx, tx, spaceID, allIDs); err != nil {
					return err
				}
				deletedMessages = len(allIDs)
				for _, v := range victims {
					payload := map[string]any{"message_id": v.id, "conversation_id": v.convID}
					if v.threadRootID != "" {
						payload["thread_root_id"] = v.threadRootID
					}
					if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "message.deleted", v.id, payload); err != nil {
						return err
					}
				}
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET access_version=nextval('space_access_versions') WHERE id=$1`, spaceID); err != nil {
			return err
		}
		var actorName string
		_ = tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id=$1`, actorID).Scan(&actorName)
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "member.banned", targetUserID, map[string]any{
			"user_id":              targetUserID,
			"username":             targetName,
			"reason":               reason,
			"delete_message_hours": deleteMessageHours,
			"deleted_messages":     deletedMessages,
		}); err != nil {
			return err
		}
		if err := notifySpaceControlTx(ctx, tx, map[string]any{"type": "member.removed", "space_id": spaceID, "user_ids": []string{targetUserID}}); err != nil {
			return err
		}
		ban = &SpaceBan{
			SpaceID:        spaceID,
			UserID:         targetUserID,
			Username:       targetName,
			AvatarVersion:  targetAvatar,
			BannedByUserID: actorID,
			BannedByName:   actorName,
			Reason:         reason,
			CreatedAt:      createdAt,
		}
		return nil
	})
	return ban, deletedMessages, err
}

func (db *Database) UnbanSpaceMember(ctx context.Context, actorID, spaceID, targetUserID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(PermissionMembersBan) {
			return ErrSpaceForbidden
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_bans WHERE space_id=$1 AND user_id=$2`, spaceID, targetUserID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, "member.unbanned", targetUserID, map[string]any{
			"user_id": targetUserID,
		})
		return err
	})
}

func (db *Database) SetSpaceMemberTimeout(ctx context.Context, actorID, spaceID, targetUserID string, durationSeconds int, reason string) (*time.Time, error) {
	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) > 500 {
		return nil, ErrSpaceInvalid
	}
	if durationSeconds < 0 || durationSeconds > 28*24*3600 {
		return nil, ErrSpaceInvalid
	}
	var until *time.Time
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(PermissionMembersTimeout) {
			return ErrSpaceForbidden
		}
		if err := outrankedMemberTx(ctx, tx, access, actorID, spaceID, targetUserID); err != nil {
			return err
		}
		if durationSeconds > 0 {
			t := time.Now().UTC().Add(time.Duration(durationSeconds) * time.Second)
			until = &t
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_members SET timed_out_until=$3 WHERE space_id=$1 AND user_id=$2`, spaceID, targetUserID, until)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET access_version=nextval('space_access_versions') WHERE id=$1`, spaceID); err != nil {
			return err
		}
		eventType := "member.timeout_cleared"
		payload := map[string]any{"user_id": targetUserID}
		if until != nil {
			eventType = "member.timed_out"
			payload["timed_out_until"] = until.Format(time.RFC3339)
			payload["duration_seconds"] = durationSeconds
			if reason != "" {
				payload["reason"] = reason
			}
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, eventType, targetUserID, payload); err != nil {
			return err
		}
		return notifySpaceControlTx(ctx, tx, map[string]any{
			"type":     "member.roles_updated",
			"space_id": spaceID,
			"user_ids": []string{targetUserID},
		})
	})
	return until, err
}

func (db *Database) BulkDeleteSpaceMessages(ctx context.Context, actorID, spaceID, conversationID string, messageIDs []string) ([]string, error) {
	seen := map[string]bool{}
	unique := make([]string, 0, len(messageIDs))
	for _, id := range messageIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	if len(unique) == 0 || len(unique) > 100 {
		return nil, ErrSpaceInvalid
	}
	deleted := []string{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		permissions, err := messagePermissionsTx(ctx, tx, actorID, spaceID, conversationID)
		if err != nil {
			return err
		}
		if !permissions.Has(PermissionMessagesRead) {
			return ErrSpaceForbidden
		}
		canManage := permissions.Has(PermissionMessagesManage)
		canWrite := permissions.Has(PermissionMessagesWrite)
		if !canManage && !canWrite {
			return ErrSpaceForbidden
		}
		type targetRow struct {
			id             string
			senderID       string
			threadRootID   string
			isPrivate      bool
			privateMembers []string
			replyIDs       []string
		}
		targets := make([]targetRow, 0, len(unique))
		allCleanup := []string{}
		cleanupSeen := map[string]bool{}
		anyPrivateThread := false
		for _, id := range unique {
			var row targetRow
			row.id = id
			err := tx.QueryRowContext(ctx, `SELECT sender_user_id,COALESCE(thread_root_id,'')
				FROM space_messages
				WHERE id=$1 AND space_id=$2 AND COALESCE(conversation_id,'')=$3 FOR UPDATE`,
				id, spaceID, conversationID).Scan(&row.senderID, &row.threadRootID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if row.senderID == actorID {
				if !canWrite && !canManage {
					return ErrSpaceForbidden
				}
			} else if !canManage {
				return ErrSpaceForbidden
			}
			rootCheck := row.threadRootID
			if rootCheck == "" {
				rootCheck = row.id
			}
			if err := canViewThreadTx(ctx, tx, actorID, spaceID, conversationID, rootCheck); err != nil {
				return err
			}
			_ = tx.QueryRowContext(ctx, `SELECT is_private FROM space_threads WHERE root_message_id=$1`, rootCheck).Scan(&row.isPrivate)
			if row.isPrivate {
				anyPrivateThread = true
				row.privateMembers, _ = idsTx(ctx, tx, `SELECT user_id FROM space_thread_members WHERE root_message_id=$1`, rootCheck)
			}
			if row.threadRootID == "" {
				row.replyIDs, err = threadReplyIDsTx(ctx, tx, spaceID, row.id)
				if err != nil {
					return err
				}
			}
			targets = append(targets, row)
			if !cleanupSeen[row.id] {
				cleanupSeen[row.id] = true
				allCleanup = append(allCleanup, row.id)
			}
			for _, rID := range row.replyIDs {
				if !cleanupSeen[rID] {
					cleanupSeen[rID] = true
					allCleanup = append(allCleanup, rID)
				}
			}
		}
		if len(targets) == 0 {
			return nil
		}
		if err := cleanupSpaceMessagesTx(ctx, tx, spaceID, allCleanup); err != nil {
			return err
		}
		for _, t := range targets {
			deleted = append(deleted, t.id)
			emitDeleted := func(targetID string, payload map[string]any) error {
				if !t.isPrivate {
					_, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "message.deleted", targetID, payload)
					return err
				}
				for _, memberID := range t.privateMembers {
					scoped := make(map[string]any, len(payload)+1)
					for k, v := range payload {
						scoped[k] = v
					}
					scoped["viewer_user_id"] = memberID
					if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "message.deleted", targetID, scoped); err != nil {
						return err
					}
				}
				return nil
			}
			for _, replyID := range t.replyIDs {
				if err := emitDeleted(replyID, map[string]any{
					"message_id": replyID, "conversation_id": conversationID, "thread_root_id": t.id,
				}); err != nil {
					return err
				}
			}
			payload := map[string]any{"message_id": t.id, "conversation_id": conversationID}
			if t.threadRootID != "" {
				payload["thread_root_id"] = t.threadRootID
			}
			if err := emitDeleted(t.id, payload); err != nil {
				return err
			}
		}
		// Record bulk delete audit event only for Space channels without private threads.
		isSpaceChannel := conversationID == ""
		if !isSpaceChannel {
			var aud string
			_ = tx.QueryRowContext(ctx, `SELECT audience FROM space_conversations WHERE id=$1`, conversationID).Scan(&aud)
			isSpaceChannel = aud == ChannelAudienceSpace
		}
		if isSpaceChannel && !anyPrivateThread {
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "message.bulk_deleted", conversationID, map[string]any{
				"conversation_id": conversationID,
				"count":           len(deleted),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return deleted, err
}
