package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/misty-org/misty-server/internal/platform/security"
)

// A public browser session is a grant for one text timeline. It cannot act
// as the creator, read other threads or fetch raw agent message bodies.
func browserGuestAudienceTx(ctx context.Context, tx *sql.Tx, user, space, channel, thread string) error {
	if err := requireActiveAccountTx(ctx, tx, user); err != nil {
		return ErrGuestLinkNotFound
	}
	if err := guestThreadAudienceTx(ctx, tx, user, space, channel, thread); err != nil {
		return err
	}
	var maker string
	err := tx.QueryRowContext(ctx, `SELECT t.maker_user_id FROM space_agent_threads t
   JOIN spaces s ON s.id=t.space_id JOIN space_conversations c ON c.id=t.channel_id AND c.space_id=s.id
   JOIN space_agents a ON a.agent_id=c.agent_id AND a.space_id=s.id
   WHERE t.id=$1 AND s.id=$2 AND c.id=$3 AND NOT s.is_personal
    AND t.personal_agent_id IS NULL AND t.general_space_ref IS NULL AND NOT t.imported
    AND c.audience='space' AND c.archived_at IS NULL AND a.visibility='public'`, thread, space, channel).Scan(&maker)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrGuestLinkNotFound
	}
	if err != nil {
		return err
	}
	if maker != user {
		if err := requireSpaceAuthorityTx(ctx, tx, space, user, PermissionAdministrator); err != nil {
			return ErrGuestLinkNotFound
		}
	}
	return nil
}

type GuestBrowserRequest struct {
	Action    string             `json:"action"`
	Token     string             `json:"token"`
	Session   string             `json:"session"`
	Name      string             `json:"name"`
	Before    int64              `json:"before"`
	Text      string             `json:"text"`
	Files     []GuestCommentFile `json:"files,omitempty"`
	RequestID string             `json:"request_id"`
}

type GuestBrowserView struct {
	Session   string                `json:"session,omitempty"`
	Title     string                `json:"title,omitempty"`
	Scope     string                `json:"scope"`
	ExpiresAt time.Time             `json:"expires_at"`
	Messages  []GuestBrowserMessage `json:"messages,omitempty"`
	Before    int64                 `json:"before,omitempty"`
}

type browserGuestAccess struct {
	link, space, channel, thread, owner, name string
}

func (d *Database) GuestBrowser(ctx context.Context, in GuestBrowserRequest) (*GuestBrowserView, error) {
	if in.Files != nil && (in.Action != "comment" || !validGuestFiles(in.Files)) {
		return nil, ErrSpaceInvalid
	}
	switch in.Action {
	case "open":
		in.Name = strings.TrimSpace(in.Name)
		if !strings.HasPrefix(in.Token, "view_") || len(in.Token) != 48 || in.Session != "" {
			return nil, ErrGuestLinkNotFound
		}
		if in.Name == "" || utf8.RuneCountInString(in.Name) > 80 || strings.IndexFunc(in.Name, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) >= 0 {
			return nil, ErrSpaceInvalid
		}
	case "page", "check", "comment", "leave":
		if len(in.Session) != 43 || in.Token != "" || in.Before < 0 {
			return nil, ErrGuestLinkNotFound
		}
	default:
		return nil, ErrSpaceInvalid
	}
	out := &GuestBrowserView{}
	err := d.serviceTx(ctx, func(tx *sql.Tx) error {
		if in.Action == "leave" {
			_, err := tx.ExecContext(ctx, `DELETE FROM guest_browser_sessions WHERE session_hash=$1`, hashGuestToken(in.Session))
			return err
		}
		var a browserGuestAccess
		var limit *int
		var uses int
		var expired bool
		var linkExpires time.Time
		filter := "l.token_hash=$1"
		proof := hashGuestToken(in.Token)
		if in.Action != "open" {
			filter = "l.id=(SELECT link_id FROM guest_browser_sessions WHERE session_hash=$1 AND expires_at>now())"
			proof = hashGuestToken(in.Session)
		}
		err := tx.QueryRowContext(ctx, `SELECT l.id,l.space_id,l.conversation_id,l.thread_id,l.created_by,l.scope,l.expires_at,
   l.expires_at<=now(),l.max_uses,l.use_count,COALESCE(t.title,'')
   FROM space_guest_links l JOIN spaces s ON s.id=l.space_id JOIN space_agent_threads t ON t.id=l.thread_id
   WHERE l.browser_view AND s.guest_links_enabled AND l.revoked_at IS NULL AND l.expires_at IS NOT NULL AND `+filter+` FOR UPDATE OF l`, proof).
			Scan(&a.link, &a.space, &a.channel, &a.thread, &a.owner, &out.Scope, &linkExpires, &expired, &limit, &uses, &out.Title)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGuestLinkNotFound
		}
		if err != nil {
			return err
		}
		if expired {
			return ErrGuestLinkExpired
		}
		if err := browserGuestAudienceTx(ctx, tx, a.owner, a.space, a.channel, a.thread); err != nil {
			return err
		}
		if in.Action == "open" {
			if limit != nil && uses >= *limit {
				return ErrGuestLinkExhausted
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM guest_browser_sessions WHERE session_hash IN
    (SELECT session_hash FROM guest_browser_sessions WHERE expires_at<=now() ORDER BY expires_at LIMIT 100 FOR UPDATE SKIP LOCKED)`); err != nil {
				return err
			}
			raw, err := security.GenerateSecureToken()
			if err != nil {
				return err
			}
			out.Session = raw
			if _, err := tx.ExecContext(ctx, `UPDATE space_guest_links SET use_count=use_count+1 WHERE id=$1`, a.link); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO guest_browser_sessions(session_hash,link_id,guest_name,expires_at)
     VALUES($1,$2,$3,LEAST($4,now()+interval '1 hour')) RETURNING expires_at`, hashGuestToken(raw), a.link, in.Name, linkExpires).Scan(&out.ExpiresAt); err != nil {
				return err
			}
		} else {
			if err := tx.QueryRowContext(ctx, `SELECT guest_name,expires_at FROM guest_browser_sessions WHERE session_hash=$1 AND link_id=$2 AND expires_at>now() FOR SHARE`, proof, a.link).Scan(&a.name, &out.ExpiresAt); err != nil {
				return ErrGuestLinkNotFound
			}
		}
		if in.Action == "check" {
			return nil
		}
		if in.Action == "comment" {
			if out.Scope != "comment" {
				return ErrGuestLinkReadOnly
			}
			if err := d.browserCommentTx(ctx, tx, a, in); err != nil {
				return err
			}
		}
		return d.browserMessagesTx(ctx, tx, a.thread, in.Before, out)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (d *Database) browserCommentTx(ctx context.Context, tx *sql.Tx, a browserGuestAccess, in GuestBrowserRequest) error {
	text := strings.TrimSpace(in.Text)
	if len(text) == 0 || len(text) > 16000 || len(in.RequestID) < 8 || len(in.RequestID) > 128 {
		return ErrSpaceInvalid
	}
	nonce := "guest_" + hashGuestToken(in.Session+"\x00"+in.RequestID)
	content := map[string]any{"text": text, "guest_name": a.name, "guest_link_id": a.link}
	if len(in.Files) != 0 {
		content["guest_files"] = in.Files
	}
	body, err := json.Marshal(content)
	if err != nil {
		return err
	}
	if len(body) > MaxAgentMessageBytes {
		return ErrSpaceInvalid
	}
	existing, err := d.agentMessageByNonceTx(ctx, tx, a.thread, a.owner, nonce)
	if err != nil {
		return err
	}
	if existing != nil {
		if existing.Kind == "comment" && bytes.Equal(existing.Body, body) {
			return nil
		}
		return ErrSpaceInvalid
	}
	if err := RequireStorageRoomTx(ctx, tx, a.owner, a.space, int64(len(body)+atRestOverhead)); err != nil {
		return err
	}
	return d.insertAgentMessageTx(ctx, tx, &agentChannel{spaceID: a.space, conversationID: a.channel}, a.thread, &AgentThreadMessage{
		Kind: "comment", Body: body, ClientNonce: nonce, SenderUserID: a.owner,
	})
}
