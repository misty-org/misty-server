package db

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const maxGlobalChatMembers = 24

type GlobalChat struct {
	LastAt      *time.Time    `json:"last_at,omitempty"`
	LastPreview string        `json:"last_preview,omitempty"`
	ID          string        `json:"id"`
	Kind        string        `json:"kind"`
	Title       string        `json:"title"`
	LastSeq     int64         `json:"last_seq"`
	ReadSeq     int64         `json:"read_seq"`
	Members     []Person      `json:"members"`
	Agents      []GlobalAgent `json:"agents"`
}
type GlobalAgent struct {
	Portrait      string `json:"portrait"`
	Name          string `json:"name"`
	PublicationID string `json:"publication_id"`
	JoinSeq       int64  `json:"join_seq"`
}
type GlobalChatInput struct {
	UserIDs      []string `json:"user_ids"`
	Title        string   `json:"title"`
	ShareHistory bool     `json:"share_history"`
}

func notifyGlobalChatTx(ctx context.Context, tx *sql.Tx, id string, extra ...string) error {
	users, err := idsTx(ctx, tx, `SELECT user_id FROM global_chat_members WHERE chat_id=$1`, id)
	if err != nil {
		return err
	}
	return socialNoticeTx(ctx, tx, append(users, extra...), "direct.changed", id)
}

func globalChatTx(ctx context.Context, tx *sql.Tx, user, id string, lock bool) (GlobalChat, error) {
	c := GlobalChat{Members: []Person{}, Agents: []GlobalAgent{}}
	query := `SELECT c.id,c.title,CASE WHEN c.pair_key IS NULL THEN 'group' ELSE 'direct' END,c.last_seq,m.read_seq
   FROM global_chats c JOIN global_chat_members m ON m.chat_id=c.id WHERE c.id=$1 AND m.user_id=$2`
	if lock {
		query += " FOR UPDATE OF c,m"
	}
	err := tx.QueryRowContext(ctx, query, id, user).Scan(&c.ID, &c.Title, &c.Kind, &c.LastSeq, &c.ReadSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrSpaceNotFound
	}
	if err != nil {
		return c, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT u.id,u.username,u.avatar_version,u.avatar_decoration,u.banner_version,m.joined_at
  FROM global_chat_members m JOIN users u ON u.id=m.user_id AND u.lifecycle_state='active' WHERE m.chat_id=$1 ORDER BY m.joined_at,u.id`, id)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	ids := []string{}
	present := false
	for rows.Next() {
		var p Person
		if err = rows.Scan(&p.UserID, &p.Username, &p.AvatarVersion, &p.AvatarDecoration, &p.BannerVersion, &p.Since); err != nil {
			return c, err
		}
		if p.UserID == user {
			present = true
		}
		ids = append(ids, p.UserID)
		c.Members = append(c.Members, p)
	}
	if err = rows.Err(); err != nil {
		return c, err
	}
	if !present || (c.Kind == "direct" && len(ids) != 2) {
		return c, ErrSpaceNotFound
	}
	if err = requireUnblockedGroupTx(ctx, tx, ids); err != nil {
		return c, err
	}
	var a GlobalAgent
	err = tx.QueryRowContext(ctx, `SELECT p.name,g.publication_id,g.join_seq,p.portrait FROM global_chat_agents g JOIN agent_publications p ON p.id=g.publication_id
 JOIN personal_agent_identities i ON i.id=p.source_id AND i.owner_id=g.invited_by
 JOIN users u ON u.id=i.owner_id AND u.lifecycle_state='active'
 JOIN security_domains d ON d.id=i.domain_id AND d.owner_user_id=i.owner_id AND d.kind='personal' AND d.lifecycle_state='active'
 WHERE g.chat_id=$1`, id).Scan(&a.Name, &a.PublicationID, &a.JoinSeq, &a.Portrait)
	if err == nil {
		c.Agents = append(c.Agents, a)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return c, err
	}
	return c, nil
}

func (db *Database) GlobalChats(ctx context.Context, user string) ([]GlobalChat, error) {
	out := []GlobalChat{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		ids, err := idsTx(ctx, tx, `SELECT c.id FROM global_chats c JOIN global_chat_members m ON m.chat_id=c.id WHERE m.user_id=$1 ORDER BY c.updated_at DESC,c.id`, user)
		if err != nil {
			return err
		}
		for _, id := range ids {
			chat, err := globalChatTx(ctx, tx, user, id, false)
			if errors.Is(err, ErrSpaceForbidden) || errors.Is(err, ErrSpaceNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if chat.LastSeq > 0 {
				var mid string
				var sealed []byte
				err = tx.QueryRowContext(ctx, `SELECT m.id,m.body,m.created_at FROM global_messages m
                    JOIN global_chat_members gm ON gm.chat_id=m.chat_id AND gm.user_id=$3
                    WHERE m.chat_id=$1 AND m.seq=$2 AND m.sender_user_id IS NOT NULL
                    AND NOT EXISTS(SELECT FROM user_blocks b WHERE
                    (b.blocker_id=$3 AND b.blocked_id=m.sender_user_id) OR
                    (b.blocked_id=$3 AND b.blocker_id=m.sender_user_id))`, id, chat.LastSeq, user).Scan(&mid, &sealed, &chat.LastAt)
				if err == nil {
					plain, err := db.openAtRest("global_messages", "body", mid, sealed)
					if err != nil {
						return err
					}
					chat.LastPreview = shortMessagePreview(string(plain))
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			out = append(out, chat)
		}
		return nil
	})
	return out, err
}

func (db *Database) CreateGlobalChat(ctx context.Context, user string, in GlobalChatInput) (GlobalChat, error) {
	var out GlobalChat
	title := strings.TrimSpace(in.Title)
	if len(in.UserIDs) < 1 || len(in.UserIDs) >= maxGlobalChatMembers || utf8.RuneCountInString(title) > 80 || strings.ContainsRune(title, 0) {
		return out, ErrSpaceInvalid
	}
	ids := append([]string{user}, in.UserIDs...)
	sort.Strings(ids)
	for i, id := range ids {
		if id == "" || len(id) > 128 || (i > 0 && ids[i-1] == id) {
			return out, ErrSpaceInvalid
		}
	}
	var pair string
	if len(ids) == 2 {
		pair = agentDigest(ids)
		title = ""
	} else if !in.ShareHistory {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockSocialActorsTx(ctx, tx, ids...); err != nil {
			return err
		}
		if err := requireUnblockedGroupTx(ctx, tx, ids); err != nil {
			return err
		}
		for _, other := range in.UserIDs {
			if err := requireFriendsTx(ctx, tx, user, other); err != nil {
				return err
			}
		}
		id := "dm_" + uuid.NewString()
		if err := tx.QueryRowContext(ctx, `INSERT INTO global_chats(id,title,pair_key) VALUES($1,$2,NULLIF($3,'')) ON CONFLICT(pair_key) DO UPDATE SET pair_key=excluded.pair_key RETURNING id`, id, title, pair).Scan(&id); err != nil {
			return err
		}
		for _, actor := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO global_chat_members(chat_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, actor); err != nil {
				return err
			}
		}
		var err error
		out, err = globalChatTx(ctx, tx, user, id, true)
		if err != nil {
			return err
		}
		return notifyGlobalChatTx(ctx, tx, id)
	})
	return out, err
}

func (db *Database) AddGlobalMember(ctx context.Context, user, id, other string, shareHistory bool) (GlobalChat, error) {
	var out GlobalChat
	if !shareHistory || other == "" || other == user {
		return out, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := lockSocialActorsTx(ctx, tx, user, other); err != nil {
			return err
		}
		chat, err := globalChatTx(ctx, tx, user, id, true)
		if err != nil {
			return err
		}
		if chat.Kind != "group" || len(chat.Members) >= maxGlobalChatMembers {
			return ErrSpaceForbidden
		}
		if err = requireFriendsTx(ctx, tx, user, other); err != nil {
			return err
		}
		users := []string{other}
		for _, member := range chat.Members {
			users = append(users, member.UserID)
		}
		if err = requireUnblockedGroupTx(ctx, tx, users); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO global_chat_members(chat_id,user_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, id, other); err != nil {
			return err
		}
		out, err = globalChatTx(ctx, tx, user, id, false)
		if err != nil {
			return err
		}
		return notifyGlobalChatTx(ctx, tx, id)
	})
	return out, err
}

func (db *Database) LeaveGlobalChat(ctx context.Context, user, id string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		c, err := globalChatTx(ctx, tx, user, id, true)
		if err != nil {
			return err
		}
		if c.Kind != "group" {
			return ErrSpaceForbidden
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM global_chat_members WHERE chat_id=$1 AND user_id=$2`, id, user); err != nil {
			return err
		}
		return notifyGlobalChatTx(ctx, tx, id, user)
	})
}

func (db *Database) GlobalRead(ctx context.Context, user, id string, seq int64) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		c, err := globalChatTx(ctx, tx, user, id, true)
		if err != nil {
			return err
		}
		if seq < 0 || seq > c.LastSeq {
			return ErrSpaceInvalid
		}
		if seq <= c.ReadSeq {
			return nil
		}
		if _, err = tx.ExecContext(ctx, `UPDATE global_chat_members SET read_seq=$3 WHERE chat_id=$1 AND user_id=$2`, id, user, seq); err != nil {
			return err
		}
		return socialNoticeTx(ctx, tx, []string{user}, "direct.changed", id)
	})
}

// Inviting one's own published agent grants only future chat context.
// This is an audience boundary and never authorizes a provider invocation.
func (db *Database) InviteGlobalAgent(ctx context.Context, user, id, publication string, revision int64) (GlobalChat, error) {
	var out GlobalChat
	if !installationsEnabled() {
		return out, ErrSpaceForbidden
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		c, err := globalChatTx(ctx, tx, user, id, true)
		if err != nil {
			return err
		}
		if len(c.Agents) > 0 {
			return ErrSpaceConflict
		}
		p, err := db.scanPublication(tx.QueryRowContext(ctx, publicationSelect+` WHERE p.id=$1 AND a.owner_id=$2 FOR SHARE OF p,a`, publication, user))
		if err != nil {
			return err
		}
		if p.Revision != revision {
			return ErrSpaceConflict
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO global_chat_agents(chat_id,publication_id,invited_by,join_seq) VALUES($1,$2,$3,$4) ON CONFLICT(chat_id) DO NOTHING`, id, publication, user, c.LastSeq)
		if err != nil {
			return err
		}
		if changed, err := res.RowsAffected(); err != nil {
			return err
		} else if changed == 0 {
			return ErrSpaceConflict
		}
		out, err = globalChatTx(ctx, tx, user, id, false)
		if err != nil {
			return err
		}
		if len(out.Agents) != 1 {
			return ErrSpaceForbidden
		}
		return notifyGlobalChatTx(ctx, tx, id)
	})
	return out, err
}
