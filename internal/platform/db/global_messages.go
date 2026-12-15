package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/misty-org/misty-server/internal/platform/config"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type GlobalAttachment struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	MIME    string `json:"mime"`
	Size    int64  `json:"size"`
	BlobKey string `json:"-"`
}

type GlobalReaction struct {
	UserID string `json:"user_id"`
	Emoji  string `json:"emoji"`
}

type GlobalMessage struct {
	ID          string             `json:"id"`
	Seq         int64              `json:"seq"`
	Sender      string             `json:"sender_user_id"`
	Body        string             `json:"body"`
	CreatedAt   time.Time          `json:"created_at"`
	Reactions   []GlobalReaction   `json:"reactions"`
	Attachments []GlobalAttachment `json:"attachments"`
}

type GlobalMessagePage struct {
	Messages   []GlobalMessage `json:"messages"`
	NextBefore int64           `json:"next_before,omitempty"`
}

type GlobalAttachmentInput struct {
	ID      string `json:"artifact_id"`
	Version int64  `json:"version"`
}

type GlobalMessageInput struct {
	Notice      PushMessage             `json:"-"`
	Body        string                  `json:"body"`
	ClientNonce string                  `json:"client_nonce"`
	Attachments []GlobalAttachmentInput `json:"attachments"`
}

const globalMessageSelect = `SELECT m.id,m.seq,COALESCE(m.sender_user_id,''),m.body,m.created_at,
 COALESCE((SELECT json_agg(json_build_object('user_id',r.user_id,'emoji',r.emoji) ORDER BY r.user_id,r.emoji)
 FROM global_reactions r WHERE r.message_id=m.id),'[]'),
 COALESCE((SELECT json_agg(json_build_object('id',a.id,'name',a.name,'mime',a.mime,'size',a.byte_size) ORDER BY a.id)
 FROM global_attachments a WHERE a.message_id=m.id),'[]') FROM global_messages m`

func (db *Database) scanGlobalMessage(row interface{ Scan(...any) error }) (GlobalMessage, error) {
	var m GlobalMessage
	var body, reactions, attachments []byte
	err := row.Scan(&m.ID, &m.Seq, &m.Sender, &body, &m.CreatedAt, &reactions, &attachments)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrSpaceNotFound
	}
	if err != nil {
		return m, err
	}
	plain, err := db.openAtRest("global_messages", "body", m.ID, body)
	if err != nil {
		return m, err
	}
	m.Body = string(plain)
	if err = json.Unmarshal(reactions, &m.Reactions); err != nil {
		return m, err
	}
	return m, json.Unmarshal(attachments, &m.Attachments)
}

func (db *Database) GlobalMessages(ctx context.Context, user, id string, before int64, search string) (GlobalMessagePage, error) {
	return db.globalMessages(ctx, user, id, before, search, "")
}

// Agent context is a separate projection. The grant begins after join_seq,
// excludes private attachments and never expands into historic messages.
func (db *Database) GlobalAgentContext(ctx context.Context, user, id, publication string) (GlobalMessagePage, error) {
	if publication == "" {
		return GlobalMessagePage{}, ErrSpaceInvalid
	}
	if !installationsEnabled() || config.Getenv("MISTY_SOCIAL") != "1" {
		return GlobalMessagePage{}, ErrSpaceForbidden
	}
	return db.globalMessages(ctx, user, id, 0, "", publication)
}
func (db *Database) globalMessages(ctx context.Context, user, id string, before int64, search, publication string) (GlobalMessagePage, error) {
	page := GlobalMessagePage{Messages: []GlobalMessage{}}
	if before < 0 || len(search) > 512 {
		return page, ErrSpaceInvalid
	}
	search = strings.ToLower(strings.TrimSpace(search))
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		chat, err := globalChatTx(ctx, tx, user, id, true)
		if err != nil {
			return err
		}
		var after int64
		if publication != "" {
			if len(chat.Agents) != 1 || chat.Agents[0].PublicationID != publication {
				return ErrSpaceForbidden
			}
			after = chat.Agents[0].JoinSeq
		}
		// Search is bounded per page and runs on decrypted, authorized rows only.
		limit := 50
		if search != "" {
			limit = 200
		}
		query := globalMessageSelect + ` WHERE m.chat_id=$1 AND m.seq>$2 AND ($3::bigint=0 OR m.seq<$3)`
		if publication != "" {
			query = `SELECT m.id,m.seq,COALESCE(m.sender_user_id,''),m.body,m.created_at,'[]'::json,'[]'::json
		    FROM global_messages m JOIN global_chat_agents g ON g.chat_id=m.chat_id
		    WHERE m.chat_id=$1 AND m.seq>$2 AND m.seq>g.join_seq AND ($3::bigint=0 OR m.seq<$3)
		    AND NOT EXISTS (SELECT FROM user_blocks b WHERE (b.blocker_id,b.blocked_id) IN
		      ((m.sender_user_id,g.invited_by),(g.invited_by,m.sender_user_id)))`
		}
		rows, err := tx.QueryContext(ctx, query+` ORDER BY m.seq DESC LIMIT $4`, id, after, before, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		var seen int
		var last int64
		for rows.Next() {
			if seen == limit || len(page.Messages) == 50 {
				page.NextBefore = last
				break
			}
			m, err := db.scanGlobalMessage(rows)
			if err != nil {
				return err
			}
			seen++
			last = m.Seq
			if search != "" && !strings.Contains(strings.ToLower(m.Body), search) {
				continue
			}
			page.Messages = append(page.Messages, m)
		}
		slices.Reverse(page.Messages)
		return rows.Err()
	})
	return page, err
}

func (db *Database) SendGlobalMessage(ctx context.Context, user, id string, in GlobalMessageInput) (GlobalMessage, error) {
	var m GlobalMessage
	in.Body = strings.TrimSpace(in.Body)
	if (in.Body == "" && len(in.Attachments) == 0) || len(in.Attachments) > 8 || !utf8.ValidString(in.Body) || utf8.RuneCountInString(in.Body) > 8000 || strings.ContainsRune(in.Body, 0) {
		return m, ErrSpaceInvalid
	}
	if _, err := cleanAgentNonce(in.ClientNonce); err != nil {
		return m, err
	}
	digest := agentDigest(in)
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		c, err := globalChatTx(ctx, tx, user, id, true)
		if err != nil {
			return err
		}
		var prior, hash string
		err = tx.QueryRowContext(ctx, `SELECT id,fingerprint FROM global_messages WHERE chat_id=$1 AND sender_user_id=$2 AND client_nonce=$3`, id, user, in.ClientNonce).Scan(&prior, &hash)
		if err == nil {
			if hash != digest {
				return ErrSpaceConflict
			}
			m, err = db.scanGlobalMessage(tx.QueryRowContext(ctx, globalMessageSelect+` WHERE m.id=$1`, prior))
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		msgID := "dm_message_" + uuid.NewString()
		stored, err := db.sealAtRest("global_messages", "body", msgID, []byte(in.Body))
		if err != nil {
			return err
		}
		bytes := int64(len(stored))
		var copies []GlobalAttachment
		for _, item := range in.Attachments {
			if item.Version < 1 {
				return ErrSpaceInvalid
			}
			source, err := personalArtifactTx(ctx, tx, user, item.ID, true)
			if errors.Is(err, ErrArtifactNotFound) {
				return ErrSpaceNotFound
			}
			if err != nil {
				return err
			}
			v, err := personalVersionTx(ctx, tx, source, item.Version)
			if errors.Is(err, ErrArtifactNotFound) {
				return ErrSpaceNotFound
			}
			if err != nil {
				return err
			}
			copies = append(copies, GlobalAttachment{ID: "dm_att_" + uuid.NewString(), Name: source.Name, MIME: source.MIME, Size: v.Size, BlobKey: v.BlobKey})
			bytes += v.Size
		}
		if err = RequireAccountStorageRoomTx(ctx, tx, user, bytes); err != nil {
			return err
		}
		seq := c.LastSeq + 1
		if _, err = tx.ExecContext(ctx, `INSERT INTO global_messages(id,chat_id,sender_user_id,seq,body,client_nonce,fingerprint) VALUES($1,$2,$3,$4,$5,$6,$7)`, msgID, id, user, seq, stored, in.ClientNonce, digest); err != nil {
			return err
		}
		for _, a := range copies {
			if _, err = tx.ExecContext(ctx, `INSERT INTO global_attachments(id,message_id,name,mime,byte_size,blob_key) VALUES($1,$2,$3,$4,$5,$6)`, a.ID, msgID, a.Name, a.MIME, a.Size, a.BlobKey); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE global_chats SET last_seq=$2,updated_at=now() WHERE id=$1`, id, seq); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE global_chat_members SET read_seq=$3 WHERE chat_id=$1 AND user_id=$2`, id, user, seq); err != nil {
			return err
		}
		for _, member := range c.Members {
			if member.UserID != user {
				if _, err = EnqueuePushTx(ctx, tx, member.UserID, "", in.Notice); err != nil {
					return err
				}
			}
		}
		m, err = db.scanGlobalMessage(tx.QueryRowContext(ctx, globalMessageSelect+` WHERE m.id=$1`, msgID))
		if err != nil {
			return err
		}
		return notifyGlobalChatTx(ctx, tx, id)
	})
	return m, err
}

func (db *Database) ReactGlobalMessage(ctx context.Context, user, id, message, emoji string, add bool) (GlobalMessage, error) {
	var m GlobalMessage
	emoji, err := normalizeMessageReactionEmoji(emoji)
	if err != nil {
		return m, err
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := globalChatTx(ctx, tx, user, id, true); err != nil {
			return err
		}
		var found bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM global_messages WHERE id=$1 AND chat_id=$2)`, message, id).Scan(&found); err != nil {
			return err
		}
		if !found {
			return ErrSpaceNotFound
		}
		stmt := `DELETE FROM global_reactions WHERE message_id=$1 AND user_id=$2 AND emoji=$3`
		if add {
			stmt = `INSERT INTO global_reactions(message_id,user_id,emoji) SELECT $1,$2,$3
    WHERE (SELECT count(*) FROM global_reactions WHERE message_id=$1 AND user_id=$2)<20 ON CONFLICT DO NOTHING`
		}
		if _, err := tx.ExecContext(ctx, stmt, message, user, emoji); err != nil {
			return err
		}
		var err error
		m, err = db.scanGlobalMessage(tx.QueryRowContext(ctx, globalMessageSelect+` WHERE m.id=$1`, message))
		if err != nil {
			return err
		}
		return notifyGlobalChatTx(ctx, tx, id)
	})
	return m, err
}

func (db *Database) GlobalAttachment(ctx context.Context, user, id, attachment string) (GlobalAttachment, error) {
	var a GlobalAttachment
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := globalChatTx(ctx, tx, user, id, true); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT a.id,a.name,a.mime,a.byte_size,a.blob_key FROM global_attachments a
   JOIN global_messages m ON m.id=a.message_id JOIN library_blobs b ON b.r2_object_key=a.blob_key AND b.lifecycle_state='ready'
   WHERE m.chat_id=$1 AND a.id=$2`, id, attachment).Scan(&a.ID, &a.Name, &a.MIME, &a.Size, &a.BlobKey)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	})
	return a, err
}
