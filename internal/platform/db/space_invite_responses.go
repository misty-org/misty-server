package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var InviteEmailMustBeConfirmed = false

var ErrSpaceJoinPending = errors.New("the join waits for an admin's approval")

func inviteBindsTo(invitedUser, invitedEmail, userID, userEmail string, emailConfirmed bool) bool {
	if invitedUser != "" {
		return invitedUser == userID
	}
	return (emailConfirmed || !InviteEmailMustBeConfirmed) && normalizeEmail(invitedEmail) == normalizeEmail(userEmail)
}

func (db *Database) RespondToSpaceInvite(ctx context.Context, userID, inviteID string, accept bool) (*Space, error) {
	return db.respondToSpaceInvite(ctx, userID, inviteID, "", accept)
}

func (db *Database) respondToSpaceInvite(ctx context.Context, userID, inviteID, tokenHash string, accept bool) (*Space, error) {
	var spaceID string
	joinPending := false
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		// Invitation creation/replacement locks the Space before the invite row.
		// Take locks in that order here too, then revalidate the locked row below.
		if accept {
			if err := lockAccountSpacesTx(ctx, tx, userID); err != nil {
				return err
			}
			err := tx.QueryRowContext(ctx, `SELECT space_id FROM space_invitations WHERE id=$1`, inviteID).Scan(&spaceID)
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
		var expires time.Time
		var invitedEmail, userEmail, invitedUser, invitedBy string
		var emailConfirmed, approveJoins bool
		if err := tx.QueryRowContext(ctx, `SELECT i.space_id,i.expires_at,i.invited_email,u.email,COALESCE(i.invited_user_id,''),
			u.email_verified_at IS NOT NULL,s.approve_joins,i.invited_by_user_id
			FROM space_invitations i JOIN users u ON u.id=$2 JOIN spaces s ON s.id=i.space_id
			WHERE i.id=$1 AND ($3='' OR i.token_hash=$3) AND i.revoked_at IS NULL AND i.consumed_at IS NULL
      AND s.lifecycle_state='active' AND NOT EXISTS(SELECT FROM user_blocks b
       WHERE (b.blocker_id=$2 AND b.blocked_id IN (i.invited_by_user_id,s.owner_user_id))
          OR (b.blocked_id=$2 AND b.blocker_id IN (i.invited_by_user_id,s.owner_user_id)))
			FOR UPDATE OF i`, inviteID, userID, tokenHash).Scan(&spaceID, &expires, &invitedEmail, &userEmail, &invitedUser,
			&emailConfirmed, &approveJoins, &invitedBy); errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceInviteNotFound
		} else if err != nil {
			return err
		}
		if !inviteBindsTo(invitedUser, invitedEmail, userID, userEmail, emailConfirmed) {
			return ErrSpaceInviteNotFound
		}
		if time.Now().After(expires) {
			_, _ = tx.ExecContext(ctx, `DELETE FROM space_invitations WHERE id=$1`, inviteID)
			return ErrSpaceInviteExpired
		}
		if !accept {
			_, err := tx.ExecContext(ctx, `UPDATE space_invitations SET revoked_at=NOW() WHERE id=$1`, inviteID)
			return err
		}
		if banned, err := isSpaceBannedTx(ctx, tx, spaceID, userID); err != nil {
			return err
		} else if banned {
			return ErrSpaceBanned
		}
		if err := requireSpaceRoomTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_invitations
			SET invited_user_id=$1,consumed_at=NOW(),join_outcome=CASE WHEN $3 THEN 'pending' ELSE 'joined' END WHERE id=$2`, userID, inviteID, approveJoins); err != nil {
			return err
		}
		if approveJoins {
			result, err := tx.ExecContext(ctx, `INSERT INTO space_join_requests(space_id,user_id,invited_by_user_id) VALUES($1,$2,$3)
				ON CONFLICT(space_id,user_id) DO NOTHING`, spaceID, userID, invitedBy)
			if err != nil {
				return err
			}
			if added, _ := result.RowsAffected(); added == 1 {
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
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "member.joined", userID, map[string]any{})
		return err
	})
	if err != nil || !accept {
		return nil, err
	}
	if joinPending {
		return nil, ErrSpaceJoinPending
	}
	return db.SpaceByID(ctx, userID, spaceID)
}

func (db *Database) SpaceInvitationPreview(
	ctx context.Context,
	tokenHash string,
) (*SpaceInvitationPreview, error) {
	out := &SpaceInvitationPreview{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT s.name,u.username,i.invited_email,i.expires_at,
            (SELECT count(*) FROM space_members m WHERE m.space_id=i.space_id),
            (SELECT count(*) FROM space_conversations c WHERE c.space_id=i.space_id AND c.audience='space'
               AND c.visible_to_space)
			FROM space_invitations i
			JOIN spaces s ON s.id=i.space_id
			JOIN users u ON u.id=i.invited_by_user_id
			WHERE i.token_hash=$1 AND i.revoked_at IS NULL AND i.consumed_at IS NULL
			  AND i.expires_at>NOW() AND s.lifecycle_state='active'
      AND NOT EXISTS(SELECT FROM user_blocks b
       WHERE (b.blocker_id=i.invited_user_id AND b.blocked_id IN (i.invited_by_user_id,s.owner_user_id))
          OR (b.blocked_id=i.invited_user_id AND b.blocker_id IN (i.invited_by_user_id,s.owner_user_id)))`, tokenHash).
			Scan(&out.SpaceName, &out.InviterName, &out.InvitedEmail, &out.ExpiresAt, &out.MemberCount, &out.ChannelCount)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceInviteNotFound
	}
	return out, err
}

func (db *Database) RespondToSpaceInviteToken(
	ctx context.Context,
	userID, tokenHash string,
	accept bool,
) (*Space, error) {
	var inviteID string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT id FROM space_invitations
			WHERE token_hash=$1 AND revoked_at IS NULL AND consumed_at IS NULL AND expires_at>NOW()`,
			tokenHash).Scan(&inviteID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSpaceInviteNotFound
	}
	if err != nil {
		return nil, err
	}
	return db.respondToSpaceInvite(ctx, userID, inviteID, tokenHash, accept)
}

func (db *Database) RemoveSpaceMember(ctx context.Context, ownerID, spaceID, memberID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireMemberRemovalTx(ctx, tx, ownerID, spaceID, memberID); err != nil {
			return err
		}
		if err := dropMemberPrivateChannelsTx(ctx, tx, spaceID, memberID, ownerID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_conversation_members cm USING space_conversations c WHERE cm.conversation_id=c.id AND c.space_id=$1 AND cm.user_id=$2`, spaceID, memberID); err != nil {
			return err
		}

		if err := notifySharedBuildChatsOnMemberDepartureTx(ctx, tx, spaceID, memberID); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `DELETE FROM space_members WHERE space_id=$1 AND user_id=$2 AND role='member'`, spaceID, memberID)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return ErrSpaceNotFound
		}
		if err := MarkSpaceMemoryFilesDepartedTx(ctx, tx, spaceID, memberID); err != nil {
			return err
		}
		if err := archiveSpaceWorkspacesTx(ctx, tx, spaceID, memberID); err != nil {
			return err
		}

		if _, err = recordSpaceEventTx(ctx, tx, spaceID, ownerID, "member.removed", memberID, map[string]any{}); err != nil {
			return err
		}
		return notifySpaceControlTx(ctx, tx, map[string]any{"type": "member.removed", "space_id": spaceID, "user_ids": []string{memberID}})
	})
}

func (db *Database) LeaveSpace(ctx context.Context, userID, spaceID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		role, err := requireSpaceMemberTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if role == "owner" {
			return ErrSpaceInvalid
		}
		if err := dropMemberPrivateChannelsTx(ctx, tx, spaceID, userID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_conversation_members cm USING space_conversations c WHERE cm.conversation_id=c.id AND c.space_id=$1 AND cm.user_id=$2`, spaceID, userID); err != nil {
			return err
		}

		if err := notifySharedBuildChatsOnMemberDepartureTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_members WHERE space_id=$1 AND user_id=$2`, spaceID, userID); err != nil {
			return err
		}
		if err := MarkSpaceMemoryFilesDepartedTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if err := archiveSpaceWorkspacesTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}

		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "member.left", userID, map[string]any{}); err != nil {
			return err
		}
		return notifySpaceControlTx(ctx, tx, map[string]any{"type": "member.left", "space_id": spaceID, "user_ids": []string{userID}})
	})
}
