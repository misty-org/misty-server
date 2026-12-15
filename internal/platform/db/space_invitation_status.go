package db

import (
	"context"
	"database/sql"
	"errors"
)

// InvitationStatus is only for an authenticated recipient who already accepted.
// Never return the invite, inviter, or Space metadata on an inaccessible outcome.
type InvitationStatus struct {
	State   string `json:"state"`
	SpaceID string `json:"space_id,omitempty"`
}

func (db *Database) ConsumedInvitationStatus(ctx context.Context, userID, hash string) (InvitationStatus, error) {
	var result InvitationStatus
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var id string
		var member, pending bool
		err := tx.QueryRowContext(ctx, `SELECT i.space_id, COALESCE(i.join_outcome,''),
   EXISTS(SELECT FROM space_members m WHERE m.space_id=i.space_id AND m.user_id=$1),
   EXISTS(SELECT FROM space_join_requests r WHERE r.space_id=i.space_id AND r.user_id=$1)
   FROM space_invitations i JOIN spaces s ON s.id=i.space_id
   WHERE i.invited_user_id=$1 AND i.token_hash=$2 AND i.consumed_at IS NOT NULL
   AND i.revoked_at IS NULL AND i.expires_at>NOW() AND s.lifecycle_state='active'
   AND NOT EXISTS(SELECT FROM user_blocks b
    WHERE (b.blocker_id=$1 AND b.blocked_id IN (i.invited_by_user_id, s.owner_user_id))
       OR (b.blocked_id=$1 AND b.blocker_id IN (i.invited_by_user_id, s.owner_user_id)))`, userID, hash).Scan(&id, &result.State, &member, &pending)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceInviteNotFound
		}
		if err != nil {
			return err
		}
		if result.State == "denied" || (result.State == "pending" && pending) {
			return nil
		}
		if !member {
			return ErrSpaceInviteNotFound
		}
		if _, err := requireSpaceMemberTx(ctx, tx, id, userID); err != nil {
			if errors.Is(err, ErrSpaceForbidden) {
				return ErrSpaceInviteNotFound
			}
			return err
		}
		result.State = "joined"
		result.SpaceID = id
		return nil
	})
	if err != nil {
		return InvitationStatus{}, err
	}
	return result, nil
}
