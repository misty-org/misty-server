package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/misty-org/misty-server/internal/spaces"
)

func requireSpaceOwnerTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	role, err := requireSpaceMemberTx(ctx, tx, spaceID, userID)
	if err != nil {
		return err
	}
	if role != "owner" {
		return ErrSpaceForbidden
	}
	return nil
}

func recordSpaceEventTx(ctx context.Context, tx *sql.Tx, spaceID, userID, eventType, entityID string, payload any) (int64, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO space_events(space_id,event_type,actor_user_id,entity_id,payload)
		VALUES($1,$2,NULLIF($3,''),NULLIF($4,''),$5) RETURNING id`, spaceID, eventType, userID, entityID, raw).Scan(&id)
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `SELECT pg_notify('misty_space_events',$1)`, fmt.Sprint(id))
	return id, err
}

const (
	SpaceControlChannel     = "misty_space_control"
	SpaceControlLimit       = 7999
	spaceControlNotifyBytes = 7000
)

func (db *Database) NotifySpaceControl(ctx context.Context, payload []byte) error {
	if db == nil || db.Conn == nil {
		return nil
	}
	if len(payload) > SpaceControlLimit {
		return ErrHostControlTooLarge
	}
	_, err := db.Conn.ExecContext(ctx, `SELECT pg_notify($1,$2)`, SpaceControlChannel, string(payload))
	return err
}

func (db *Database) ActiveSpaceMemberIDs(ctx context.Context, spaceID string) ([]string, error) {
	members := []string{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT m.user_id FROM space_members m
			JOIN spaces s ON s.id=m.space_id AND s.lifecycle_state='active'
			WHERE m.space_id=$1`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var userID string
			if err := rows.Scan(&userID); err != nil {
				return err
			}
			members = append(members, userID)
		}
		return rows.Err()
	})
	return members, err
}

func notifySpaceControlTx(ctx context.Context, tx *sql.Tx, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	fields, isMap := payload.(map[string]any)
	userIDs, hasUsers := fields["user_ids"].([]string)
	if len(raw) <= spaceControlNotifyBytes || !isMap || !hasUsers || len(userIDs) < 2 {
		// The version tells a client which of two changes is the newer one, whatever order they arrive in.
		_, err = tx.ExecContext(ctx, `SELECT pg_notify('misty_space_control',($1::jsonb || jsonb_build_object('access_version',
			COALESCE((SELECT access_version FROM spaces WHERE id=$1::jsonb->>'space_id'),0)))::text)`, string(raw))
		return err
	}
	// Postgres writes each notice with a space after every comma and colon, and adds the version to it.
	const perUser, forVersion = 4, 64
	base := len(raw) + forVersion
	for _, userID := range userIDs {
		base -= len(userID) + 3
	}
	for start := 0; start < len(userIDs); {
		end, size := start, base
		for end < len(userIDs) && (end == start || size+len(userIDs[end])+perUser <= spaceControlNotifyBytes) {
			size += len(userIDs[end]) + perUser
			end++
		}
		chunk := make(map[string]any, len(fields))
		for key, value := range fields {
			chunk[key] = value
		}
		chunk["user_ids"] = userIDs[start:end]
		if err := notifySpaceControlTx(ctx, tx, chunk); err != nil {
			return err
		}
		start = end
	}
	return nil
}

func (db *Database) ListSpaces(ctx context.Context, userID string) ([]Space, error) {
	spaces := []Space{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT s.id,s.owner_user_id,s.name,m.role,
			(SELECT count(*) FROM space_members sm WHERE sm.space_id=s.id),
			(SELECT count(*) FROM space_invitations si WHERE si.space_id=s.id AND si.expires_at>NOW()
			  AND si.revoked_at IS NULL AND si.consumed_at IS NULL),
			(EXISTS(SELECT 1 FROM space_members sm WHERE sm.space_id=s.id AND sm.role='member') OR
			 EXISTS(SELECT 1 FROM space_invitations si WHERE si.space_id=s.id AND si.expires_at>NOW() AND si.revoked_at IS NULL AND si.consumed_at IS NULL)),
			s.avatar_version,s.avatar_decoration,s.trash_retention_days,s.created_at,s.updated_at,s.general_channel_name,s.general_channel_topic,s.access_version
			FROM spaces s JOIN space_members m ON m.space_id=s.id
			WHERE m.user_id=$1 AND s.lifecycle_state='active' ORDER BY s.updated_at DESC`, userID)
		if err != nil {
			return err
		}
		versions := []int64{}
		for rows.Next() {
			var space Space
			var version int64
			if err := rows.Scan(&space.ID, &space.OwnerUserID, &space.Name, &space.Role, &space.MemberCount, &space.PendingCount, &space.IsShared, &space.AvatarVersion, &space.AvatarDecoration, &space.TrashRetentionDays, &space.CreatedAt, &space.UpdatedAt, &space.GeneralName, &space.GeneralTopic, &version); err != nil {
				rows.Close()
				return err
			}
			spaces, versions = append(spaces, space), append(versions, version)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for index := range spaces {
			access, err := spaceAccessAtTx(ctx, tx, spaces[index].ID, versions[index])
			if err != nil {
				return err
			}
			if member, ok := access.member(userID); ok {
				spaces[index].Permissions = member.base.List()
			}
		}
		return nil
	})
	return spaces, err
}

func (db *Database) SpaceByID(ctx context.Context, userID, spaceID string) (*Space, error) {
	out := &Space{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT s.id,s.owner_user_id,s.name,m.role,
			(SELECT count(*) FROM space_members sm WHERE sm.space_id=s.id),
			(SELECT count(*) FROM space_invitations si WHERE si.space_id=s.id AND si.expires_at>NOW()
			  AND si.revoked_at IS NULL AND si.consumed_at IS NULL),
			(EXISTS(SELECT 1 FROM space_members sm WHERE sm.space_id=s.id AND sm.role='member') OR
			 EXISTS(SELECT 1 FROM space_invitations si WHERE si.space_id=s.id AND si.expires_at>NOW() AND si.revoked_at IS NULL AND si.consumed_at IS NULL)),
			s.avatar_version,s.avatar_decoration,s.trash_retention_days,s.created_at,s.updated_at,s.general_channel_name,s.general_channel_topic
			FROM spaces s JOIN space_members m ON m.space_id=s.id
			WHERE s.id=$1 AND m.user_id=$2 AND s.lifecycle_state='active'`, spaceID, userID).Scan(&out.ID, &out.OwnerUserID, &out.Name, &out.Role, &out.MemberCount, &out.PendingCount, &out.IsShared, &out.AvatarVersion, &out.AvatarDecoration, &out.TrashRetentionDays, &out.CreatedAt, &out.UpdatedAt, &out.GeneralName, &out.GeneralTopic); err != nil {
			return err
		}
		permissions, err := spacePermissionListTx(ctx, tx, spaceID, userID)
		out.Permissions = permissions
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceNotFound
	}
	if err != nil {
		return nil, err
	}
	return out, err
}

func (db *Database) RenameSpace(ctx context.Context, userID, spaceID, name string) (*Space, error) {
	name, err := normalizeSpaceName(name)
	if err != nil {
		return nil, err
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, PermissionSpaceRename); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET name=$1,updated_at=NOW() WHERE id=$2`, name, spaceID); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space.updated", spaceID, map[string]any{"name": name})
		return err
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceByID(ctx, userID, spaceID)
}

func (db *Database) RenameGeneralChannel(ctx context.Context, userID, spaceID, name string) (*Space, error) {
	name, err := normalizeConversationTitle(name)
	if err != nil {
		return nil, err
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, PermissionChannelsManage); err != nil {
			return err
		}
		var prev string
		_ = tx.QueryRowContext(ctx, `SELECT general_channel_name FROM spaces WHERE id=$1`, spaceID).Scan(&prev)
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET general_channel_name=$1,updated_at=NOW() WHERE id=$2`, name, spaceID); err != nil {
			return err
		}
		if prev != name {
			_, _ = insertSystemMessageTx(ctx, tx, spaceID, "", userID, "renamed", usernameForSystemTx(ctx, tx, userID)+" renamed the channel to #"+name)
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space.updated", spaceID, map[string]any{"general_channel_name": name})
		return err
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceByID(ctx, userID, spaceID)
}

func (db *Database) SetGeneralChannelTopic(ctx context.Context, userID, spaceID, topic string) (*Space, error) {
	topic, err := normalizeConversationTopic(topic)
	if err != nil {
		return nil, err
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, PermissionChannelsManage); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET general_channel_topic=$1,updated_at=NOW() WHERE id=$2`, topic, spaceID); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space.updated", spaceID, map[string]any{"general_channel_topic": topic})
		return err
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceByID(ctx, userID, spaceID)
}

func (db *Database) SetSpaceTrashRetention(ctx context.Context, userID, spaceID string, days int) (*Space, error) {
	switch days {
	case 7, 14, 30, 60, 90:
	default:
		return nil, ErrSpaceInvalid
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpacePermissionTx(ctx, tx, userID, spaceID, PermissionArtifactsManage); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET trash_retention_days=$1,updated_at=NOW() WHERE id=$2`, days, spaceID); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space.updated", spaceID, map[string]any{"trash_retention_days": days})
		return err
	})
	if err != nil {
		return nil, err
	}
	return db.SpaceByID(ctx, userID, spaceID)
}

func (db *Database) DeleteSpace(ctx context.Context, userID, spaceID, confirmation string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, spaces.PermissionSpaceDelete); err != nil {
			return err
		}
		var name string
		if err := tx.QueryRowContext(ctx, `SELECT s.name FROM spaces s WHERE s.id=$1 FOR UPDATE`, spaceID).Scan(&name); err != nil {
			return err
		}
		if confirmation != name {
			return ErrSpaceInvalid
		}
		rows, err := tx.QueryContext(ctx, `SELECT user_id FROM space_members WHERE space_id=$1`, spaceID)
		if err != nil {
			return err
		}
		memberIDs := []string{}
		for rows.Next() {
			var memberID string
			if err := rows.Scan(&memberID); err != nil {
				rows.Close()
				return err
			}
			memberIDs = append(memberIDs, memberID)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}

		if err := notifySpaceControlTx(ctx, tx, map[string]any{"type": "space.deleted", "space_id": spaceID, "user_ids": memberIDs}); err != nil {
			return err
		}

		if err := MarkSpaceMemoryFilesDepartedTx(ctx, tx, spaceID, ""); err != nil {
			return err
		}
		if err := archiveSpaceWorkspacesTx(ctx, tx, spaceID, ""); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space.deletion_requested", spaceID, map[string]any{"recover_days": 30}); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE spaces SET lifecycle_state='pending_deletion',deletion_requested_at=NOW(),permanent_delete_after=NOW()+INTERVAL '30 days',updated_at=NOW() WHERE id=$1`, spaceID)
		return err
	})
}

func (db *Database) SpaceMembers(ctx context.Context, userID, spaceID string) ([]SpaceMember, error) {
	members := []SpaceMember{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		roleIDs, err := spaceMemberRoleIDsTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT m.space_id,m.user_id,
			COALESCE(NULLIF(m.nickname,''),NULLIF(u.display_name,''),u.username),
			u.username,COALESCE(u.display_name,''),COALESCE(m.nickname,''),COALESCE(u.about_me,''),COALESCE(u.pronouns,''),
			u.email,m.role,m.joined_at,m.read_message_seq,u.avatar_version,m.space_avatar_version,u.banner_version,u.avatar_decoration,m.portrait_slot,m.timed_out_until
			FROM space_members m
			JOIN users u ON u.id=m.user_id
			WHERE m.space_id=$1
			ORDER BY CASE m.role WHEN 'owner' THEN 0 ELSE 1 END,COALESCE(NULLIF(m.nickname,''),NULLIF(u.display_name,''),u.username)`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m SpaceMember
			var timedOut sql.NullTime
			if err := rows.Scan(&m.SpaceID, &m.UserID, &m.Name, &m.Username, &m.DisplayName, &m.Nickname, &m.AboutMe, &m.Pronouns, &m.Email, &m.Role, &m.JoinedAt, &m.ReadSeq, &m.AvatarVersion, &m.SpaceAvatarVersion, &m.BannerVersion, &m.AvatarDecoration, &m.PortraitSlot, &timedOut); err != nil {
				return err
			}
			if timedOut.Valid && timedOut.Time.After(time.Now().UTC()) {
				t := timedOut.Time.UTC()
				m.TimedOutUntil = &t
			}
			m.RoleIDs = roleIDs[m.UserID]
			if m.RoleIDs == nil {
				m.RoleIDs = []string{}
			}
			members = append(members, m)
		}
		return rows.Err()
	})
	return members, err
}
