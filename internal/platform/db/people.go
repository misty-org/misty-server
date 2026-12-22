package db

import (
	"context"
	"database/sql"
	"errors"
)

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
