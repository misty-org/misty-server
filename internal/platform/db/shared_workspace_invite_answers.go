package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

func (db *Database) CancelSharedWorkspaceInvite(ctx context.Context, userID, spaceID, workspaceID, inviteID string) (*SharedWorkspaceAccess, error) {
	var out *SharedWorkspaceAccess
	err := db.inShared(ctx, userID, spaceID, workspaceID, func(tx *sql.Tx, w *sharedHeld) error {
		if err := w.requireKeeperTx(ctx, tx, userID); err != nil {
			return err
		}
		var invitedUserID string
		err := tx.QueryRowContext(ctx, `UPDATE space_shared_workspace_invites
			SET status='canceled',resolved_at=now()
			WHERE id=$1 AND space_id=$2 AND workspace_id=$3 AND status='pending'
			RETURNING COALESCE(invited_user_id,'')`, inviteID, spaceID, w.ID).Scan(&invitedUserID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceInviteNotFound
		}
		if err != nil {
			return err
		}
		if invitedUserID != "" {
			if err := notifyInviteeTx(ctx, tx, spaceID, invitedUserID); err != nil {
				return err
			}
		}
		if err := w.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		out, err = sharedWorkspaceAccessTx(ctx, tx, w, userID)
		return err
	})
	return out, err
}

func (db *Database) IncomingSharedWorkspaceInvites(ctx context.Context, userID string) ([]SharedWorkspaceInvite, error) {
	items := []SharedWorkspaceInvite{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := expireSharedWorkspaceInvitesTx(ctx, tx, ""); err != nil {
			return err
		}
		return eachRowTx(ctx, tx, func(rows *sql.Rows) error {
			var inv SharedWorkspaceInvite
			if err := rows.Scan(&inv.ID, &inv.SpaceID, &inv.SpaceName, &inv.WorkspaceID, &inv.WorkspaceName,
				&inv.IdentifierKind, &inv.Identifier, &inv.InvitedUserID, &inv.InvitedUsername,
				&inv.InvitedByUserID, &inv.InviterName, &inv.Status, &inv.ExpiresAt, &inv.CreatedAt); err != nil {
				return err
			}
			items = append(items, inv)
			return nil
		}, `SELECT i.id,i.space_id,s.name,i.workspace_id,w.name,i.identifier_kind,i.identifier,
			COALESCE(i.invited_user_id,''),COALESCE(invited.username,''),i.invited_by_user_id,COALESCE(inviter.username,''),
			i.status,i.expires_at,i.created_at
			FROM space_shared_workspace_invites i
			JOIN spaces s ON s.id=i.space_id AND s.lifecycle_state='active'
			JOIN space_shared_workspaces w ON w.id=i.workspace_id AND w.archived_at IS NULL
			JOIN users me ON me.id=$1
			LEFT JOIN users invited ON invited.id=i.invited_user_id
			LEFT JOIN users inviter ON inviter.id=i.invited_by_user_id
			WHERE i.status='pending' AND i.expires_at>now()
			  AND (
			      i.invited_user_id=$1
			      OR (i.identifier_kind='email' AND lower(i.identifier)=lower(me.email))
			      OR (i.identifier_kind='username' AND lower(i.identifier)=lower(me.username))
			  )
			  AND NOT EXISTS(SELECT 1 FROM user_blocks b
			      WHERE (b.blocker_id=$1 AND b.blocked_id IN (i.invited_by_user_id,s.owner_user_id))
			         OR (b.blocked_id=$1 AND b.blocker_id IN (i.invited_by_user_id,s.owner_user_id)))
			ORDER BY i.created_at DESC,i.id`, userID)
	})
	return items, err
}

func sharedInviteBindsTo(kind, identifier, invitedUserID, userID, userEmail, userName string, emailConfirmed bool) bool {
	if invitedUserID != "" {
		return invitedUserID == userID
	}
	switch kind {
	case SharedInviteKindEmail:
		return (emailConfirmed || !InviteEmailMustBeConfirmed) && normalizeEmail(identifier) == normalizeEmail(userEmail)
	case SharedInviteKindUsername:
		return strings.EqualFold(identifier, userName)
	case SharedInviteKindGitHub:
		// Unbound GitHub-handle invites use a 122-bit random invite ID and bind on acceptance.
		return true
	default:
		return false
	}
}

func (db *Database) RespondSharedWorkspaceInvite(ctx context.Context, userID, inviteID string, accept bool) (*SharedWorkspace, error) {
	var out *SharedWorkspace
	joinPending := false
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var spaceID, workspaceID string
		if accept {
			if err := lockAccountSpacesTx(ctx, tx, userID); err != nil {
				return err
			}
			err := tx.QueryRowContext(ctx, `SELECT space_id,workspace_id FROM space_shared_workspace_invites WHERE id=$1`, inviteID).
				Scan(&spaceID, &workspaceID)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrSpaceInviteNotFound
			}
			if err != nil {
				return err
			}
			if err := lockSpacePeopleTx(ctx, tx, spaceID); err != nil {
				return err
			}
		}
		var kind, identifier, invitedUser, invitedBy, spaceOwnerID, userEmail, userName string
		var expiresAt time.Time
		var emailConfirmed, approveJoins bool
		err := tx.QueryRowContext(ctx, `SELECT i.space_id,i.workspace_id,i.identifier_kind,i.identifier,
			COALESCE(i.invited_user_id,''),i.invited_by_user_id,i.expires_at,
			s.owner_user_id,s.approve_joins,u.email,u.username,u.email_verified_at IS NOT NULL
			FROM space_shared_workspace_invites i
			JOIN spaces s ON s.id=i.space_id AND s.lifecycle_state='active'
			JOIN space_shared_workspaces w ON w.id=i.workspace_id
			JOIN users u ON u.id=$2
			WHERE i.id=$1 AND i.status='pending'
			  AND NOT EXISTS(SELECT 1 FROM user_blocks b
			      WHERE (b.blocker_id=$2 AND b.blocked_id IN (i.invited_by_user_id,s.owner_user_id))
			         OR (b.blocked_id=$2 AND b.blocker_id IN (i.invited_by_user_id,s.owner_user_id)))
			FOR UPDATE OF i`, inviteID, userID).
			Scan(&spaceID, &workspaceID, &kind, &identifier, &invitedUser, &invitedBy, &expiresAt,
				&spaceOwnerID, &approveJoins, &userEmail, &userName, &emailConfirmed)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceInviteNotFound
		}
		if err != nil {
			return err
		}
		if !sharedInviteBindsTo(kind, identifier, invitedUser, userID, userEmail, userName, emailConfirmed) {
			return ErrSpaceInviteNotFound
		}
		if time.Now().After(expiresAt) {
			_, _ = tx.ExecContext(ctx, `UPDATE space_shared_workspace_invites SET status='expired',resolved_at=now() WHERE id=$1`, inviteID)
			return ErrSpaceInviteExpired
		}
		if !accept {
			_, err = tx.ExecContext(ctx, `UPDATE space_shared_workspace_invites SET status='declined',resolved_at=now() WHERE id=$1`, inviteID)
			return err
		}

		var inSpace bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`, spaceID, userID).Scan(&inSpace); err != nil {
			return err
		}
		if !inSpace {
			if err := requireSpaceRoomTx(ctx, tx, userID); err != nil {
				return err
			}
			if err := requireSpaceSharingRoomTx(ctx, tx, spaceOwnerID, spaceID); err != nil {
				return err
			}
			if approveJoins {
				res, err := tx.ExecContext(ctx, `INSERT INTO space_join_requests(space_id,user_id,invited_by_user_id)
					VALUES($1,$2,$3) ON CONFLICT(space_id,user_id) DO NOTHING`, spaceID, userID, invitedBy)
				if err != nil {
					return err
				}
				if added, _ := res.RowsAffected(); added == 1 {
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
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "member.joined", userID, map[string]any{}); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO space_shared_workspace_members(workspace_id,space_id,user_id,added_by)
			VALUES($1,$2,$3,$4) ON CONFLICT(workspace_id,user_id) DO NOTHING`, workspaceID, spaceID, userID, invitedBy); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_shared_workspace_invites
			SET status='accepted',invited_user_id=$2,resolved_at=now() WHERE id=$1`, inviteID, userID); err != nil {
			return err
		}
		held := &sharedHeld{ID: workspaceID, SpaceID: spaceID}
		if err := held.tellTx(ctx, tx, userID, sharedNote{}); err != nil {
			return err
		}
		out, err = sharedWorkspaceTx(ctx, tx, spaceID, workspaceID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if joinPending {
		return nil, ErrSpaceJoinPending
	}
	return out, nil
}
