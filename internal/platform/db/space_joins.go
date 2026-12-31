package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type SpaceJoinRequest struct {
	UserID          string    `json:"user_id"`
	Name            string    `json:"name"`
	AvatarVersion   int64     `json:"avatar_version"`
	InvitedByUserID string    `json:"invited_by_user_id"`
	InvitedByName   string    `json:"invited_by_name"`
	CreatedAt       time.Time `json:"created_at"`
}

func requireSpaceModeratorTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	access, err := memberAccessTx(ctx, tx, spaceID, userID)
	if err != nil {
		return err
	}
	if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(PermissionMembersRemove) {
		return ErrSpaceForbidden
	}
	return nil
}

func spaceModeratorTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) (bool, error) {
	err := requireSpaceModeratorTx(ctx, tx, spaceID, userID)
	if errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) {
		return false, nil
	}
	return err == nil, err
}

func recordJoinRequestTx(ctx context.Context, tx *sql.Tx, spaceID, userID string) error {
	var request SpaceJoinRequest
	err := tx.QueryRowContext(ctx, `SELECT r.user_id,u.username,u.avatar_version,COALESCE(r.invited_by_user_id,''),
		COALESCE(b.username,''),r.created_at
		FROM space_join_requests r JOIN users u ON u.id=r.user_id LEFT JOIN users b ON b.id=r.invited_by_user_id
		WHERE r.space_id=$1 AND r.user_id=$2`, spaceID, userID).Scan(&request.UserID, &request.Name, &request.AvatarVersion,
		&request.InvitedByUserID, &request.InvitedByName, &request.CreatedAt)
	if err != nil {
		return err
	}
	_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "member.requested", userID, request)
	return err
}

func (db *Database) SpaceJoinRequests(ctx context.Context, userID, spaceID string) ([]SpaceJoinRequest, error) {
	requests := []SpaceJoinRequest{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceModeratorTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT r.user_id,u.username,u.avatar_version,COALESCE(r.invited_by_user_id,''),
			COALESCE(b.username,''),r.created_at
			FROM space_join_requests r JOIN users u ON u.id=r.user_id LEFT JOIN users b ON b.id=r.invited_by_user_id
			WHERE r.space_id=$1 ORDER BY r.created_at LIMIT 500`, spaceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var request SpaceJoinRequest
			if err := rows.Scan(&request.UserID, &request.Name, &request.AvatarVersion, &request.InvitedByUserID,
				&request.InvitedByName, &request.CreatedAt); err != nil {
				return err
			}
			requests = append(requests, request)
		}
		return rows.Err()
	})
	return requests, err
}

func (db *Database) DecideSpaceJoin(ctx context.Context, userID, spaceID, joinerID string, approve bool) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceModeratorTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if approve {
			if err := lockAccountSpacesTx(ctx, tx, joinerID); err != nil {
				return err
			}
			if err := lockSpacePeopleTx(ctx, tx, spaceID); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM space_join_requests WHERE space_id=$1 AND user_id=$2`, spaceID, joinerID)
		if err != nil {
			return err
		}
		if removed, _ := res.RowsAffected(); removed != 1 {
			return ErrSpaceNotFound
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "member.request_decided", joinerID,
			map[string]any{"user_id": joinerID, "approved": approve}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_invitations SET join_outcome=CASE WHEN $3 THEN 'joined' ELSE 'denied' END WHERE space_id=$1 AND invited_user_id=$2 AND join_outcome='pending' AND revoked_at IS NULL`, spaceID, joinerID, approve); err != nil {
			return err
		}
		if !approve {
			return nil
		}
		if banned, err := isSpaceBannedTx(ctx, tx, spaceID, joinerID); err != nil {
			return err
		} else if banned {
			return ErrSpaceBanned
		}
		if err := requireSpaceRoomTx(ctx, tx, joinerID); err != nil {
			return err
		}
		if err := addSpaceMembershipTx(ctx, tx, spaceID, joinerID, "member"); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, spaceID, userID, "member.joined", joinerID, map[string]any{})
		return err
	})
}

type SpaceSecurity struct {
	ApproveJoins        bool `json:"approve_joins"`
	RequireSecondFactor bool `json:"require_second_factor"`
}

func (db *Database) SpaceSecuritySettings(ctx context.Context, userID, spaceID string) (SpaceSecurity, error) {
	var settings SpaceSecurity
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT approve_joins,require_second_factor FROM spaces WHERE id=$1`, spaceID).
			Scan(&settings.ApproveJoins, &settings.RequireSecondFactor)
	})
	return settings, err
}

func (db *Database) SetSpaceSecurity(ctx context.Context, userID, spaceID string, settings SpaceSecurity) (SpaceSecurity, error) {
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionAdministrator) {
			return ErrSpaceForbidden
		}
		if settings.RequireSecondFactor {
			var has bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_second_factors WHERE user_id=$1 AND confirmed_at IS NOT NULL)`,
				userID).Scan(&has); err != nil {
				return err
			}
			if !has {
				return ErrSecondFactorNeeded
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE spaces SET approve_joins=$2,require_second_factor=$3 WHERE id=$1`,
			spaceID, settings.ApproveJoins, settings.RequireSecondFactor)
		return err
	})
	return settings, err
}

var ErrSecondFactorNeeded = errors.New("a second factor is needed first")
