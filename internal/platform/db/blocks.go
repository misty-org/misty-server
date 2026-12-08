package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/misty-org/misty-server/internal/avatars"
)

type Person struct {
	UserID           string             `json:"user_id"`
	Username         string             `json:"username"`
	AvatarVersion    int64              `json:"avatar_version"`
	AvatarDecoration avatars.Decoration `json:"avatar_decoration"`
	BannerVersion    int64              `json:"banner_version"`
	Since            time.Time          `json:"since"`
}

func blockedEitherWayTx(ctx context.Context, tx *sql.Tx, a, b string) (bool, error) {
	var blocked bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM user_blocks WHERE (blocker_id=$1 AND blocked_id=$2) OR (blocker_id=$2 AND blocked_id=$1))`, a, b).Scan(&blocked)
	return blocked, err
}

func activeUserIDTx(ctx context.Context, tx *sql.Tx, userID string) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND lifecycle_state='active')`, userID).Scan(&ok)
	return ok, err
}

func (db *Database) Blocked(ctx context.Context, userID string) ([]Person, error) {
	out := []Person{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT u.id,u.username,u.avatar_version,u.avatar_decoration,u.banner_version,b.created_at
			FROM user_blocks b JOIN users u ON u.id=b.blocked_id
			WHERE b.blocker_id=$1 ORDER BY lower(u.username)`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var person Person
			if err := rows.Scan(&person.UserID, &person.Username, &person.AvatarVersion, &person.AvatarDecoration, &person.BannerVersion, &person.Since); err != nil {
				return err
			}
			out = append(out, person)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) Block(ctx context.Context, userID, otherID string) error {
	if userID == otherID {
		return ErrSpaceInvalid
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if ok, err := activeUserIDTx(ctx, tx, otherID); err != nil {
			return err
		} else if !ok {
			return ErrSpaceNotFound
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO user_blocks(blocker_id,blocked_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, userID, otherID)
		return err
	})
}

func (db *Database) Unblock(ctx context.Context, userID, otherID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM user_blocks WHERE blocker_id=$1 AND blocked_id=$2`, userID, otherID)
		return err
	})
}
