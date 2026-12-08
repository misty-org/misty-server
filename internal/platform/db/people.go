package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/misty-org/misty-server/internal/avatars"
)

type SharedSpace struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	AvatarVersion    int64              `json:"avatar_version"`
	AvatarDecoration avatars.Decoration `json:"avatar_decoration"`
}

func requireOtherPersonTx(ctx context.Context, tx *sql.Tx, viewerID, otherID string) error {
	if viewerID == "" || otherID == "" || viewerID == otherID {
		return ErrSpaceNotFound
	}
	if ok, err := activeUserIDTx(ctx, tx, otherID); err != nil {
		return err
	} else if !ok {
		return ErrSpaceNotFound
	}
	return nil
}

func (db *Database) PersonAvatarReference(ctx context.Context, otherID string) (UserAvatarReference, error) {
	var avatar UserAvatarReference
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT avatar_version,COALESCE(avatar_object_key,'avatars/'||id) FROM users WHERE id=$1 AND lifecycle_state='active'`, otherID).Scan(&avatar.Version, &avatar.ObjectKey)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	})
	return avatar, err
}

func (db *Database) PersonBannerReference(ctx context.Context, viewerID, otherID string) (UserBannerReference, error) {
	var banner UserBannerReference
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireOtherPersonTx(ctx, tx, viewerID, otherID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT banner_version,COALESCE(banner_object_key,'banners/'||id) FROM users WHERE id=$1`, otherID).Scan(&banner.Version, &banner.ObjectKey)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	})
	return banner, err
}

func (db *Database) SharedSpaces(ctx context.Context, viewerID, otherID string) ([]SharedSpace, error) {
	out := []SharedSpace{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireOtherPersonTx(ctx, tx, viewerID, otherID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT s.id,s.name,s.avatar_version,s.avatar_decoration FROM spaces s
			JOIN space_members a ON a.space_id=s.id AND a.user_id=$1
			JOIN space_members b ON b.space_id=s.id AND b.user_id=$2
			WHERE s.lifecycle_state='active'
			ORDER BY lower(s.name),s.id`, viewerID, otherID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var space SharedSpace
			if err := rows.Scan(&space.ID, &space.Name, &space.AvatarVersion, &space.AvatarDecoration); err != nil {
				return err
			}
			out = append(out, space)
		}
		return rows.Err()
	})
	return out, err
}
