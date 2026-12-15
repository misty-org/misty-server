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
		if err := lockSocialActorsTx(ctx, tx, userID, otherID); err != nil {
			return err
		}
		if ok, err := activeUserIDTx(ctx, tx, otherID); err != nil {
			return err
		} else if !ok {
			return ErrSpaceNotFound
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_blocks(blocker_id,blocked_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, userID, otherID); err != nil {
			return err
		}
		if err := disconnectSocialPairTx(ctx, tx, userID, otherID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE personal_library_grants SET revoked_at=now()
 WHERE revoked_at IS NULL AND ((owner_id=$1 AND recipient_id=$2) OR (owner_id=$2 AND recipient_id=$1))`, userID, otherID)
		if err != nil {
			return err
		}
		if changed, err := res.RowsAffected(); err != nil {
			return err
		} else if changed != 0 {
			if err := socialNoticeTx(ctx, tx, []string{userID, otherID}, "library.changed", ""); err != nil {
				return err
			}
		}
		return announceDirectsBetweenTx(ctx, tx, userID, otherID)
	})
}

func (db *Database) Unblock(ctx context.Context, userID, otherID string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := lockSocialActorsTx(ctx, tx, userID, otherID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_blocks WHERE blocker_id=$1 AND blocked_id=$2`, userID, otherID); err != nil {
			return err
		}
		return announceDirectsBetweenTx(ctx, tx, userID, otherID)
	})
}

type DirectChat struct {
	SpaceID        string
	ConversationID string
}

func directsBetweenTx(ctx context.Context, tx *sql.Tx, a, b string) ([]DirectChat, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.space_id,c.id FROM space_conversations c
		WHERE c.audience='direct' AND c.left_at IS NULL
		  AND EXISTS(SELECT 1 FROM space_conversation_members m WHERE m.conversation_id=c.id AND m.user_id=$1)
		  AND EXISTS(SELECT 1 FROM space_conversation_members m WHERE m.conversation_id=c.id AND m.user_id=$2)
		ORDER BY c.space_id,c.id`, a, b)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DirectChat{}
	for rows.Next() {
		var item DirectChat
		if err := rows.Scan(&item.SpaceID, &item.ConversationID); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func announceDirectsBetweenTx(ctx context.Context, tx *sql.Tx, actorID, otherID string) error {
	directs, err := directsBetweenTx(ctx, tx, actorID, otherID)
	if err != nil {
		return err
	}
	for _, direct := range directs {
		if err := recordPrivateConversationEventTx(ctx, tx, direct.SpaceID, actorID, "conversation.updated", direct.ConversationID); err != nil {
			return err
		}
	}
	return nil
}

func (db *Database) DirectChatsBetween(ctx context.Context, a, b string) ([]DirectChat, error) {
	var out []DirectChat
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = directsBetweenTx(ctx, tx, a, b)
		return err
	})
	return out, err
}
