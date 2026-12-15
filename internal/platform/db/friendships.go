package db

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/lib/pq"
)

type FriendList struct {
	Friends  []Person `json:"friends"`
	Incoming []Person `json:"incoming"`
	Outgoing []Person `json:"outgoing"`
}

func lockSocialActorsTx(ctx context.Context, tx *sql.Tx, ids ...string) error {
	sort.Strings(ids)
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('social:'||$1,0))`, id); err != nil {
			return err
		}
	}
	return nil
}

func socialNoticeTx(ctx context.Context, tx *sql.Tx, users []string, action, chat string) error {
	return notifySpaceControlTx(ctx, tx, map[string]any{"user_ids": users, "type": action, "space_id": chat, "keep_connection": true})
}

func (db *Database) Friends(ctx context.Context, user string) (FriendList, error) {
	out := FriendList{Friends: []Person{}, Incoming: []Person{}, Outgoing: []Person{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT u.id,u.username,u.avatar_version,u.avatar_decoration,u.banner_version,f.updated_at,f.accepted,f.requested_by
   FROM friendships f JOIN users u ON u.id=CASE WHEN f.low_id=$1 THEN high_id ELSE low_id END
   WHERE $1 IN (f.low_id,f.high_id) AND u.lifecycle_state='active'
   AND NOT EXISTS(SELECT FROM user_blocks b WHERE (blocker_id=$1 AND blocked_id=u.id) OR (blocker_id=u.id AND blocked_id=$1))
   ORDER BY lower(u.username)`, user)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p Person
			var accepted bool
			var by string
			if err = rows.Scan(&p.UserID, &p.Username, &p.AvatarVersion, &p.AvatarDecoration, &p.BannerVersion, &p.Since, &accepted, &by); err != nil {
				return err
			}
			switch {
			case accepted:
				out.Friends = append(out.Friends, p)
			case by == user:
				out.Outgoing = append(out.Outgoing, p)
			default:
				out.Incoming = append(out.Incoming, p)
			}
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) RequestFriend(ctx context.Context, user, username string) error {
	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	if username == "" || len(username) > 128 {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		var other string
		err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE lower(username)=lower($1) AND lifecycle_state='active'`, username).Scan(&other)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		if err != nil {
			return err
		}
		if user == other {
			return ErrSpaceInvalid
		}
		if err = lockSocialActorsTx(ctx, tx, user, other); err != nil {
			return err
		}
		blocked, err := blockedEitherWayTx(ctx, tx, user, other)
		if err != nil {
			return err
		}
		if blocked {
			return ErrSpaceNotFound
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO friendships(low_id,high_id,requested_by) VALUES(least($1::text,$2::text),greatest($1,$2),$1) ON CONFLICT DO NOTHING`, user, other)
		if err != nil {
			return err
		}
		return socialNoticeTx(ctx, tx, []string{user, other}, "friends.changed", "")
	})
}

func (db *Database) RespondFriend(ctx context.Context, user, other string, accept bool) error {
	if user == other || other == "" {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockSocialActorsTx(ctx, tx, user, other); err != nil {
			return err
		}
		query := `DELETE FROM friendships WHERE low_id=least($1::text,$2::text) AND high_id=greatest($1,$2)`
		if accept {
			blocked, err := blockedEitherWayTx(ctx, tx, user, other)
			if err != nil {
				return err
			}
			if blocked {
				return ErrSpaceNotFound
			}
			query = `UPDATE friendships SET accepted=true,updated_at=now() WHERE low_id=least($1::text,$2::text) AND high_id=greatest($1,$2) AND requested_by=$2`
		}
		res, err := tx.ExecContext(ctx, query, user, other)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrSpaceNotFound
		}
		return socialNoticeTx(ctx, tx, []string{user, other}, "friends.changed", "")
	})
}

func requireFriendsTx(ctx context.Context, tx *sql.Tx, user, other string) error {
	var accepted bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM friendships f JOIN users u ON u.id=$2 AND u.lifecycle_state='active'
 WHERE f.low_id=least($1::text,$2::text) AND f.high_id=greatest($1,$2) AND accepted)`, user, other).Scan(&accepted)
	if err != nil {
		return err
	}
	if !accepted {
		return ErrSpaceForbidden
	}
	return nil
}

func requireUnblockedGroupTx(ctx context.Context, tx *sql.Tx, users []string) error {
	var blocked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM user_blocks WHERE blocker_id=ANY($1) AND blocked_id=ANY($1))`, pq.Array(users)).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return ErrSpaceForbidden
	}
	return nil
}

func disconnectSocialPairTx(ctx context.Context, tx *sql.Tx, user, other string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM friendships WHERE low_id=least($1::text,$2::text) AND high_id=greatest($1,$2)`, user, other); err != nil {
		return err
	}
	ids, err := idsTx(ctx, tx, `SELECT c.id FROM global_chats c JOIN global_chat_members a ON a.chat_id=c.id AND a.user_id=$1
  JOIN global_chat_members b ON b.chat_id=c.id AND b.user_id=$2 ORDER BY c.id FOR UPDATE OF c`, user, other)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err = tx.ExecContext(ctx, `DELETE FROM global_chat_agents g USING global_chats c WHERE c.id=$1 AND c.pair_key IS NOT NULL AND g.chat_id=c.id`, id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM global_chat_members m USING global_chats c WHERE c.id=$1 AND c.pair_key IS NULL AND m.chat_id=c.id AND m.user_id=$2`, id, user); err != nil {
			return err
		}
		if err = notifyGlobalChatTx(ctx, tx, id, user); err != nil {
			return err
		}
	}
	return socialNoticeTx(ctx, tx, []string{user, other}, "friends.changed", "")
}
