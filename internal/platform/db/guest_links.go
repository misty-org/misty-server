package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/internal/spaces"
)

var (
	ErrGuestLinksDisabled = errors.New("guest links disabled")
	ErrGuestLinkNotFound  = errors.New("guest link not found")
	ErrGuestLinkExpired   = errors.New("guest link expired")
	ErrGuestLinkExhausted = errors.New("guest link max uses reached")
	ErrGuestLinkReadOnly  = errors.New("guest link is read-only")
)

type SpaceGuestLink struct {
	ID             string     `json:"id"`
	SpaceID        string     `json:"space_id"`
	ConversationID string     `json:"conversation_id"`
	ThreadID       string     `json:"thread_id"`
	Label          string     `json:"label"`
	Scope          string     `json:"scope"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	MaxUses        *int       `json:"max_uses,omitempty"`
	UseCount       int        `json:"use_count"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
	CreatedBy      string     `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
}

type SpaceGuestLinkCreateInput struct {
	BrowserView bool
	Label       string
	Scope       string
	ExpiresAt   *time.Time
	MaxUses     *int
}

type GuestThreadView struct {
	LinkID         string               `json:"link_id"`
	SpaceID        string               `json:"space_id"`
	ConversationID string               `json:"conversation_id"`
	ThreadID       string               `json:"thread_id"`
	Title          string               `json:"title"`
	Scope          string               `json:"scope"`
	Messages       []AgentThreadMessage `json:"messages"`
}

func hashGuestToken(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])
}

func (db *Database) SpaceGuestLinksEnabled(ctx context.Context, userID, spaceID string) (bool, error) {
	var enabled bool
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT guest_links_enabled FROM spaces WHERE id=$1`, spaceID).Scan(&enabled)
	})
	return enabled, err
}

func (db *Database) SetSpaceGuestLinksEnabled(ctx context.Context, userID, spaceID string, enabled bool) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, spaces.PermissionAdministrator); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE spaces SET guest_links_enabled=$2 WHERE id=$1 AND NOT is_personal`, spaceID, enabled)
		if err != nil {
			return err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return ErrSpaceForbidden
		}
		if !enabled {
			_, err = tx.ExecContext(ctx, `UPDATE space_guest_links SET revoked_at=now() WHERE space_id=$1 AND browser_view AND revoked_at IS NULL`, spaceID)
		}
		return err
	})
}

// Guest tokens are outside a resolved environment's audience. Lock against
// grant changes, including the very first grant on an existing legacy link.
func guestThreadAudienceTx(ctx context.Context, tx *sql.Tx, user, space, channel, thread string) error {
	if personalChannel(channel) || mentionThread(thread) {
		return ErrGuestLinkNotFound
	}
	ch, _, err := agentThreadAccessTx(ctx, tx, user, space, channel, thread, true)
	if errors.Is(err, ErrSpaceNotFound) || errors.Is(err, ErrSpaceForbidden) {
		return ErrGuestLinkNotFound
	}
	if err != nil {
		return err
	}
	if !ch.canSend {
		return ErrGuestLinkNotFound
	}
	var restricted bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM space_agent_environments WHERE thread_id=$1)`, thread).Scan(&restricted); err != nil {
		return err
	}
	if restricted {
		return ErrGuestLinkNotFound
	}
	return nil
}

func (db *Database) CreateSpaceGuestLink(
	ctx context.Context,
	userID, spaceID, conversationID, threadID string,
	in SpaceGuestLinkCreateInput,
) (*SpaceGuestLink, string, error) {
	scope := strings.TrimSpace(in.Scope)
	if scope == "" {
		scope = "read"
	}
	if scope != "read" && scope != "comment" {
		return nil, "", ErrSpaceInvalid
	}
	label := strings.TrimSpace(in.Label)
	if len(label) > 120 {
		return nil, "", ErrSpaceInvalid
	}
	if in.MaxUses != nil && *in.MaxUses < 1 {
		return nil, "", ErrSpaceInvalid
	}
	rawToken, err := security.GenerateSecureToken()
	if err != nil {
		return nil, "", err
	}
	if in.BrowserView {
		if in.ExpiresAt == nil || !in.ExpiresAt.After(time.Now()) || time.Until(*in.ExpiresAt) > 365*24*time.Hour {
			return nil, "", ErrSpaceInvalid
		}
		rawToken = "view_" + rawToken
	}
	link := &SpaceGuestLink{
		ID:             "guest_" + uuid.NewString(),
		SpaceID:        spaceID,
		ConversationID: conversationID,
		ThreadID:       threadID,
		Label:          label,
		Scope:          scope,
		ExpiresAt:      in.ExpiresAt,
		MaxUses:        in.MaxUses,
		CreatedBy:      userID,
	}
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if in.BrowserView {
			if err := browserGuestAudienceTx(ctx, tx, userID, spaceID, conversationID, threadID); err != nil {
				return err
			}
		} else if err := guestThreadAudienceTx(ctx, tx, userID, spaceID, conversationID, threadID); err != nil {
			return err
		}
		var enabled bool
		if err := tx.QueryRowContext(ctx, `SELECT guest_links_enabled FROM spaces WHERE id=$1 FOR SHARE`, spaceID).Scan(&enabled); err != nil {
			return err
		}
		if !enabled {
			return ErrGuestLinksDisabled
		}
		return tx.QueryRowContext(ctx, `INSERT INTO space_guest_links(
				id,space_id,conversation_id,thread_id,token_hash,label,scope,expires_at,max_uses,created_by,browser_view
   ) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING created_at`,
			link.ID, spaceID, conversationID, threadID, hashGuestToken(rawToken),
			link.Label, link.Scope, link.ExpiresAt, link.MaxUses, userID, in.BrowserView,
		).Scan(&link.CreatedAt)
	})
	if err != nil {
		return nil, "", err
	}
	return link, rawToken, nil
}

func (db *Database) ListSpaceGuestLinks(ctx context.Context, userID, spaceID, conversationID, threadID string, browserView bool) ([]SpaceGuestLink, error) {
	links := []SpaceGuestLink{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if browserView {
			if err := browserGuestAudienceTx(ctx, tx, userID, spaceID, conversationID, threadID); err != nil {
				return err
			}
		} else if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id,conversation_id,thread_id,label,scope,expires_at,max_uses,use_count,revoked_at,created_by,created_at
			FROM space_guest_links
			WHERE space_id=$1 AND conversation_id=$2 AND thread_id=$3 AND browser_view=$4
   ORDER BY (revoked_at IS NULL AND (expires_at IS NULL OR expires_at>now())) DESC,created_at DESC LIMIT 100`, spaceID, conversationID, threadID, browserView)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item SpaceGuestLink
			if err := rows.Scan(&item.ID, &item.SpaceID, &item.ConversationID, &item.ThreadID,
				&item.Label, &item.Scope, &item.ExpiresAt, &item.MaxUses, &item.UseCount,
				&item.RevokedAt, &item.CreatedBy, &item.CreatedAt); err != nil {
				return err
			}
			links = append(links, item)
		}
		return rows.Err()
	})
	return links, err
}

func (db *Database) RevokeSpaceGuestLink(ctx context.Context, userID, spaceID, conversationID, threadID, linkID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, _, err := agentThreadAccessTx(ctx, tx, userID, spaceID, conversationID, threadID, false); err != nil {
			return err
		}
		var browser bool
		var creator string
		err := tx.QueryRowContext(ctx, `SELECT browser_view,created_by FROM space_guest_links WHERE id=$1 AND space_id=$2 AND conversation_id=$3 AND thread_id=$4`, linkID, spaceID, conversationID, threadID).Scan(&browser, &creator)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGuestLinkNotFound
		}
		if err != nil {
			return err
		}
		if browser && creator != userID {
			if err := requireSpaceAuthorityTx(ctx, tx, spaceID, userID, spaces.PermissionAdministrator); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE space_guest_links SET revoked_at=COALESCE(revoked_at, now())
			WHERE id=$1 AND space_id=$2 AND conversation_id=$3 AND thread_id=$4`,
			linkID, spaceID, conversationID, threadID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrGuestLinkNotFound
		}
		return nil
	})
}

func (db *Database) ResolveGuestThreadLink(ctx context.Context, rawToken string, limit int) (*GuestThreadView, error) {
	if strings.TrimSpace(rawToken) == "" {
		return nil, ErrGuestLinkNotFound
	}
	if limit <= 0 || limit > MaxAgentMessagePage {
		limit = DefaultAgentMessagePage
	}
	view := &GuestThreadView{Messages: []AgentThreadMessage{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var (
			createdBy string
			expiresAt *time.Time
			maxUses   *int
			useCount  int
			revokedAt *time.Time
			enabled   bool
		)
		err := tx.QueryRowContext(ctx, `SELECT l.id,l.space_id,l.conversation_id,l.thread_id,l.scope,
				l.expires_at,l.max_uses,l.use_count,l.revoked_at,s.guest_links_enabled,COALESCE(t.title,''),l.created_by
			FROM space_guest_links l
			JOIN spaces s ON s.id=l.space_id
			JOIN space_agent_threads t ON t.id=l.thread_id
			WHERE l.token_hash=$1 AND NOT l.browser_view
			FOR UPDATE OF l`, hashGuestToken(rawToken)).Scan(
			&view.LinkID, &view.SpaceID, &view.ConversationID, &view.ThreadID, &view.Scope,
			&expiresAt, &maxUses, &useCount, &revokedAt, &enabled, &view.Title, &createdBy,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGuestLinkNotFound
		}
		if err != nil {
			return err
		}
		if !enabled || revokedAt != nil {
			return ErrGuestLinkNotFound
		}
		if expiresAt != nil && time.Now().After(*expiresAt) {
			return ErrGuestLinkExpired
		}
		if maxUses != nil && useCount >= *maxUses {
			return ErrGuestLinkExhausted
		}
		if err = guestThreadAudienceTx(ctx, tx, createdBy, view.SpaceID, view.ConversationID, view.ThreadID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_guest_links SET use_count=use_count+1 WHERE id=$1`, view.LinkID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+agentMessageColumns+` FROM space_agent_messages
			WHERE thread_id=$1 ORDER BY seq DESC LIMIT $2`, view.ThreadID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			msg, err := db.scanAgentMessage(rows)
			if err != nil {
				return err
			}
			if err := hideGuestFiles(msg); err != nil {
				return err
			}
			view.Messages = append(view.Messages, *msg)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return view, nil
}

func (db *Database) PostGuestThreadComment(ctx context.Context, rawToken, guestName, text string) (*AgentThreadMessage, error) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 8000 {
		return nil, ErrSpaceInvalid
	}
	guestName = strings.TrimSpace(guestName)
	if guestName == "" {
		guestName = "Guest"
	}
	if len(guestName) > 80 {
		guestName = guestName[:80]
	}
	var created *AgentThreadMessage
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var (
			linkID         string
			spaceID        string
			conversationID string
			threadID       string
			scope          string
			createdBy      string
			expiresAt      *time.Time
			maxUses        *int
			useCount       int
			revokedAt      *time.Time
			enabled        bool
		)
		err := tx.QueryRowContext(ctx, `SELECT l.id,l.space_id,l.conversation_id,l.thread_id,l.scope,l.created_by,
				l.expires_at,l.max_uses,l.use_count,l.revoked_at,s.guest_links_enabled
			FROM space_guest_links l
			JOIN spaces s ON s.id=l.space_id
			WHERE l.token_hash=$1 AND NOT l.browser_view
			FOR UPDATE OF l`, hashGuestToken(rawToken)).Scan(
			&linkID, &spaceID, &conversationID, &threadID, &scope, &createdBy,
			&expiresAt, &maxUses, &useCount, &revokedAt, &enabled,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGuestLinkNotFound
		}
		if err != nil {
			return err
		}
		if !enabled || revokedAt != nil {
			return ErrGuestLinkNotFound
		}
		if expiresAt != nil && time.Now().After(*expiresAt) {
			return ErrGuestLinkExpired
		}
		if maxUses != nil && useCount >= *maxUses {
			return ErrGuestLinkExhausted
		}
		if err = guestThreadAudienceTx(ctx, tx, createdBy, spaceID, conversationID, threadID); err != nil {
			return err
		}
		if scope != "comment" {
			return ErrGuestLinkReadOnly
		}
		body, err := json.Marshal(map[string]any{
			"text":          text,
			"guest_name":    guestName,
			"guest_link_id": linkID,
		})
		if err != nil {
			return err
		}
		if err = RequireStorageRoomTx(ctx, tx, createdBy, spaceID, int64(len(body)+atRestOverhead)); err != nil {
			return err
		}
		msg := &AgentThreadMessage{
			SenderUserID: createdBy,
			Kind:         "comment",
			Body:         body,
			ClientNonce:  "guest_" + uuid.NewString(),
		}
		channel := &agentChannel{conversationID: conversationID, spaceID: spaceID}
		if err := db.insertAgentMessageTx(ctx, tx, channel, threadID, msg); err != nil {
			return err
		}
		created = msg
		return nil
	})
	return created, err
}
