package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/spaces"
)

type SpaceInviteLink struct {
	ID              string     `json:"id"`
	SpaceID         string     `json:"space_id"`
	Code            string     `json:"code"`
	CreatedByUserID string     `json:"created_by_user_id,omitempty"`
	CreatorName     string     `json:"creator_name,omitempty"`
	RoleID          string     `json:"role_id,omitempty"`
	RoleName        string     `json:"role_name,omitempty"`
	ChannelIDs      []string   `json:"channel_ids"`
	MaxUses         int        `json:"max_uses"`
	Uses            int        `json:"uses"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

type SpaceInviteLinkPreview struct {
	Code         string     `json:"code"`
	SpaceID      string     `json:"space_id"`
	SpaceName    string     `json:"space_name"`
	MemberCount  int        `json:"member_count"`
	ChannelCount int        `json:"channel_count"`
	RoleName     string     `json:"role_name,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
}

type CreateInviteLinkInput struct {
	RoleID         string   `json:"role_id"`
	ChannelIDs     []string `json:"channel_ids"`
	MaxUses        int      `json:"max_uses"`
	ExpiresInHours int      `json:"expires_in_hours"`
}

type WelcomeChecklistItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	ChannelID string `json:"channel_id,omitempty"`
}

type SpaceWelcome struct {
	WelcomeMessage string                 `json:"welcome_message"`
	Checklist      []WelcomeChecklistItem `json:"checklist"`
	CheckedIDs     []string               `json:"checked_ids"`
	Dismissed      bool                   `json:"dismissed"`
}

type OnboardingOption struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Emoji      string   `json:"emoji,omitempty"`
	ChannelIDs []string `json:"channel_ids"`
	RoleIDs    []string `json:"role_ids"`
}

type OnboardingQuestion struct {
	ID       string             `json:"id"`
	Question string             `json:"question"`
	Multiple bool               `json:"multiple"`
	Required bool               `json:"required"`
	Position int                `json:"position"`
	Options  []OnboardingOption `json:"options"`
}

type SpaceOnboardingState struct {
	Questions           []OnboardingQuestion `json:"questions"`
	Completed           bool                 `json:"completed"`
	SelfAssignableRoles []SpaceRole          `json:"self_assignable_roles"`
	MyRoleIDs           []string             `json:"my_role_ids"`
	MyJoinedChannelIDs  []string             `json:"my_joined_channel_ids"`
}

func isPrivilegedRolePermission(perm string) bool {
	switch perm {
	case PermissionAdministrator,
		PermissionRolesManage,
		PermissionMembersBan,
		PermissionMembersRemove,
		PermissionMembersTimeout,
		PermissionChannelsManage,
		PermissionChannelsArchive,
		PermissionMessagesManage,
		PermissionPollsManage,
		PermissionThreadsManage,
		PermissionMentionEveryone,
		PermissionAuditLogView,
		PermissionAnalyticsView,
		PermissionEmojiManage,
		PermissionVoiceMute,
		PermissionVoiceMove,
		PermissionVoiceDeafen,
		PermissionSpaceInvite,
		PermissionSpaceRename,
		PermissionAgentRulesManage,
		spaces.PermissionArtifactsManage,
		spaces.PermissionTasksManage,
		spaces.PermissionSpaceDelete,
		spaces.PermissionSpaceTransfer:
		return true
	default:
		return false
	}
}

func generateInviteLinkCode() (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (db *Database) SpaceInviteLinks(ctx context.Context, actorID, spaceID string) ([]SpaceInviteLink, error) {
	out := []SpaceInviteLink{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, actorID, PermissionSpaceInvite); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT l.id,l.space_id,l.code,COALESCE(l.created_by_user_id,''),
			COALESCE(u.username,''),COALESCE(l.role_id::text,''),COALESCE(r.name,''),l.channel_ids,
			l.max_uses,l.uses,l.expires_at,l.created_at
			FROM space_invite_links l
			LEFT JOIN users u ON u.id=l.created_by_user_id
			LEFT JOIN space_roles r ON r.id=l.role_id
			WHERE l.space_id=$1 AND l.revoked_at IS NULL
			  AND (l.expires_at IS NULL OR l.expires_at>NOW())
			  AND (l.max_uses=0 OR l.uses<l.max_uses)
			ORDER BY l.created_at DESC`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceInviteLink
			var channels pq.StringArray
			var expires sql.NullTime
			if err := rows.Scan(&item.ID, &item.SpaceID, &item.Code, &item.CreatedByUserID, &item.CreatorName,
				&item.RoleID, &item.RoleName, &channels, &item.MaxUses, &item.Uses, &expires, &item.CreatedAt); err != nil {
				return err
			}
			item.ChannelIDs = []string(channels)
			if item.ChannelIDs == nil {
				item.ChannelIDs = []string{}
			}
			if expires.Valid {
				t := expires.Time.UTC()
				item.ExpiresAt = &t
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) CreateSpaceInviteLink(ctx context.Context, actorID, spaceID string, in CreateInviteLinkInput) (*SpaceInviteLink, error) {
	if in.MaxUses < 0 || in.MaxUses > 10000 || in.ExpiresInHours < 0 || in.ExpiresInHours > 8760 {
		return nil, ErrSpaceInvalid
	}
	in.RoleID = strings.TrimSpace(in.RoleID)
	in.ChannelIDs = uniqueSpaceIDs(in.ChannelIDs)
	var expiresAt *time.Time
	if in.ExpiresInHours > 0 {
		t := time.Now().UTC().Add(time.Duration(in.ExpiresInHours) * time.Hour)
		expiresAt = &t
	}
	code, err := generateInviteLinkCode()
	if err != nil {
		return nil, err
	}
	item := &SpaceInviteLink{
		ID:              "ilink_" + uuid.NewString(),
		SpaceID:         spaceID,
		Code:            code,
		CreatedByUserID: actorID,
		RoleID:          in.RoleID,
		ChannelIDs:      in.ChannelIDs,
		MaxUses:         in.MaxUses,
		ExpiresAt:       expiresAt,
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, actorID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionSpaceInvite) {
			return ErrSpaceForbidden
		}
		if in.RoleID != "" {
			if !access.owner && !access.base.Has(PermissionRolesManage) && !access.base.Has(PermissionAdministrator) {
				return ErrSpaceForbidden
			}
			role, err := spaceRoleForUpdateTx(ctx, tx, spaceID, in.RoleID)
			if err != nil {
				return err
			}
			if role.IsDefault || !spaces.CanManageRole(access.owner, access.highest, role.Position) {
				return ErrSpaceForbidden
			}
			item.RoleName = role.Name
		}
		for _, cid := range in.ChannelIDs {
			var ok bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_conversations WHERE id=$1 AND space_id=$2 AND audience='space')`, cid, spaceID).Scan(&ok); err != nil || !ok {
				return ErrSpaceInvalid
			}
		}
		_ = tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id=$1`, actorID).Scan(&item.CreatorName)
		if err := tx.QueryRowContext(ctx, `INSERT INTO space_invite_links(
			id,space_id,code,created_by_user_id,role_id,channel_ids,max_uses,expires_at
		) VALUES($1,$2,$3,$4,NULLIF($5,'')::uuid,$6,$7,$8) RETURNING created_at`,
			item.ID, spaceID, item.Code, actorID, in.RoleID, pq.Array(in.ChannelIDs), in.MaxUses, expiresAt).Scan(&item.CreatedAt); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, "invite_link.created", item.ID, map[string]any{
			"id": item.ID, "max_uses": item.MaxUses, "role_id": item.RoleID,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return item, nil
}

func (db *Database) RevokeSpaceInviteLink(ctx context.Context, actorID, spaceID, linkID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, actorID, PermissionSpaceInvite); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_invite_links SET revoked_at=NOW() WHERE id=$1 AND space_id=$2 AND revoked_at IS NULL`, linkID, spaceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, actorID, "invite_link.revoked", linkID, map[string]any{"id": linkID})
		return err
	})
}

func (db *Database) PreviewSpaceInviteLink(ctx context.Context, code string) (*SpaceInviteLinkPreview, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, ErrSpaceInviteNotFound
	}
	out := &SpaceInviteLinkPreview{Code: code}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var expires sql.NullTime
		err := tx.QueryRowContext(ctx, `SELECT l.space_id,s.name,COALESCE(r.name,''),l.expires_at,
			(SELECT count(*) FROM space_members m WHERE m.space_id=l.space_id),
			(SELECT count(*) FROM space_conversations c WHERE c.space_id=l.space_id AND c.audience='space' AND c.visible_to_space)
			FROM space_invite_links l
			JOIN spaces s ON s.id=l.space_id
			LEFT JOIN space_roles r ON r.id=l.role_id
			WHERE l.code=$1 AND l.revoked_at IS NULL AND s.lifecycle_state='active'
			  AND (l.expires_at IS NULL OR l.expires_at>NOW())
			  AND (l.max_uses=0 OR l.uses<l.max_uses)`, code).
			Scan(&out.SpaceID, &out.SpaceName, &out.RoleName, &expires, &out.MemberCount, &out.ChannelCount)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceInviteNotFound
		}
		if err != nil {
			return err
		}
		if expires.Valid {
			t := expires.Time.UTC()
			out.ExpiresAt = &t
		}
		return nil
	})
	return out, err
}

func (db *Database) RedeemSpaceInviteLink(ctx context.Context, userID, code string) (*Space, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, ErrSpaceInviteNotFound
	}
	var spaceID string
	joinPending := false
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := lockAccountSpacesTx(ctx, tx, userID); err != nil {
			return err
		}
		var linkID, createdBy, roleID, ownerID string
		var channelIDs pq.StringArray
		var maxUses, uses int
		var expires sql.NullTime
		var approveJoins bool
		err := tx.QueryRowContext(ctx, `SELECT l.id,l.space_id,COALESCE(l.created_by_user_id,''),COALESCE(l.role_id::text,''),
			l.channel_ids,l.max_uses,l.uses,l.expires_at,s.approve_joins,s.owner_user_id
			FROM space_invite_links l JOIN spaces s ON s.id=l.space_id
			WHERE l.code=$1 AND l.revoked_at IS NULL AND s.lifecycle_state='active'
			FOR UPDATE OF l`, code).Scan(&linkID, &spaceID, &createdBy, &roleID, &channelIDs, &maxUses, &uses, &expires, &approveJoins, &ownerID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceInviteNotFound
		}
		if err != nil {
			return err
		}
		if expires.Valid && !expires.Time.After(time.Now().UTC()) {
			return ErrSpaceInviteExpired
		}
		if maxUses > 0 && uses >= maxUses {
			return ErrSpaceInviteExpired
		}
		if banned, err := isSpaceBannedTx(ctx, tx, spaceID, userID); err != nil {
			return err
		} else if banned {
			return ErrSpaceBanned
		}
		var already bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`, spaceID, userID).Scan(&already); err != nil {
			return err
		}
		if already {
			return nil
		}
		if err := lockSpacePeopleTx(ctx, tx, spaceID); err != nil {
			return err
		}
		if err := requireSpaceRoomTx(ctx, tx, userID); err != nil {
			return err
		}
		if err := requireSpaceSharingRoomTx(ctx, tx, ownerID, spaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_invite_links SET uses=uses+1 WHERE id=$1`, linkID); err != nil {
			return err
		}
		if approveJoins {
			res, err := tx.ExecContext(ctx, `INSERT INTO space_join_requests(space_id,user_id,invited_by_user_id) VALUES($1,$2,NULLIF($3,''))
				ON CONFLICT(space_id,user_id) DO NOTHING`, spaceID, userID, createdBy)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 1 {
				if err := recordJoinRequestTx(ctx, tx, spaceID, userID); err != nil {
					return err
				}
			}
			joinPending = true
			return nil
		}
		if err := addSpaceMembershipTx(ctx, tx, spaceID, userID, "member"); err != nil {
			return err
		}
		if roleID != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO space_member_roles(space_id,user_id,role_id)
				VALUES($1,$2,$3::uuid) ON CONFLICT DO NOTHING`, spaceID, userID, roleID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE spaces SET access_version=nextval('space_access_versions') WHERE id=$1`, spaceID); err != nil {
				return err
			}
		}
		if len(channelIDs) > 0 {
			access, err := spaceAccessTx(ctx, tx, spaceID)
			if err == nil {
				readers := access.readers()
				for _, cid := range channelIDs {
					if readers[cid] != nil && readers[cid][userID] {
						_, _ = tx.ExecContext(ctx, `INSERT INTO space_conversation_members(conversation_id,user_id)
							VALUES($1,$2) ON CONFLICT DO NOTHING`, cid, userID)
					}
				}
			}
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "member.joined", userID, map[string]any{"via_invite_link": linkID})
		return err
	})
	if err != nil {
		return nil, err
	}
	if joinPending {
		return nil, ErrSpaceJoinPending
	}
	return db.SpaceByID(ctx, userID, spaceID)
}
