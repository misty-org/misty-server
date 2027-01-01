package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/lib/pq"
)

const SpaceSearchMaxQuery = 500

const spaceSearchMaxWords = 32

func spaceSearchQuery(text string) string {
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
	terms := make([]string, 0, min(len(words), spaceSearchMaxWords))
	for _, word := range words[:min(len(words), spaceSearchMaxWords)] {
		terms = append(terms, "'"+word+"':*")
	}
	return strings.Join(terms, " & ")
}

// threadSeenSQL leaves out the private threads of a channel that someone isn't in. Whether they read the channel is asked
// before.
func threadSeenSQL(alias, user string) string {
	return `NOT EXISTS (SELECT 1 FROM space_threads st WHERE st.root_message_id=COALESCE(` + alias + `.thread_root_id,` + alias + `.id)
		AND st.is_private AND NOT permit_sees(` + user + `,'thread',st.root_message_id))`
}

// reads is what a search may look through: the channels and chats of a Space this person may read.
func (a *memberAccess) reads(ctx context.Context) []string {
	ids := []string{}
	for id, channel := range a.space.channels {
		if !runHides(ctx, a.userID, "channel", id) && a.in(channel).Has(PermissionMessagesRead) {
			ids = append(ids, id)
		}
	}
	return ids
}

type SpaceSearchFilter struct {
	Query          string
	FromUserID     string
	ConversationID string // "" = any, "general" = main channel (IS NULL), else conversation id
	MentionsUserID string
	Has            string // image|video|audio|file|link|sticker|poll|forward
	Before         *time.Time
	After          *time.Time
	Pinned         *bool
	AuthorKind     string // ""|person|bot
	Sort           string // ""|relevance|newest
	Limit          int
	Offset         int
}

func (f SpaceSearchFilter) HasAnyCriteria() bool {
	return strings.TrimSpace(f.Query) != "" ||
		strings.TrimSpace(f.FromUserID) != "" ||
		strings.TrimSpace(f.ConversationID) != "" ||
		strings.TrimSpace(f.MentionsUserID) != "" ||
		strings.TrimSpace(f.Has) != "" ||
		f.Before != nil ||
		f.After != nil ||
		(f.Pinned != nil && *f.Pinned) ||
		strings.TrimSpace(f.AuthorKind) != ""
}

func (db *Database) SearchSpaceMessages(ctx context.Context, userID, spaceID, text string, limit int) ([]SpaceMessage, error) {
	items, _, _, err := db.SearchSpaceMessagesFiltered(ctx, userID, spaceID, SpaceSearchFilter{
		Query: text,
		Sort:  "relevance",
		Limit: limit,
	})
	return items, err
}

func (db *Database) SearchSpaceMessagesFiltered(ctx context.Context, userID, spaceID string, f SpaceSearchFilter) ([]SpaceMessage, bool, int, error) {
	if f.Limit < 1 || f.Limit > 50 {
		f.Limit = 25
	}
	if f.Offset < 0 || f.Offset > 5000 {
		f.Offset = 0
	}
	items := []SpaceMessage{}
	hasMore := false
	total := 0
	tsQuery := spaceSearchQuery(f.Query)
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.base.Has(PermissionMessagesRead) {
			return ErrLibraryForbidden
		}
		if !f.HasAnyCriteria() {
			return nil
		}
		args := []any{spaceID, userID}
		addArg := func(val any) string {
			args = append(args, val)
			return fmt.Sprintf("$%d", len(args))
		}
		where := []string{
			"m.space_id=$1",
			"(m.conversation_id IS NULL OR m.conversation_id=ANY(" + addArg(pq.Array(access.reads(ctx))) + "))",
			threadSeenSQL("m", "$2"),
		}
		rankExpr := "0"
		if tsQuery != "" {
			qParam := addArg(tsQuery)
			where = append(where, "m.search_tsv @@ to_tsquery('simple',"+qParam+")")
			rankExpr = "ts_rank_cd(m.search_tsv,to_tsquery('simple'," + qParam + "))"
		} else if rawQ := strings.TrimSpace(f.Query); rawQ != "" {
			qParam := addArg("%" + rawQ + "%")
			where = append(where, "m.content::text ILIKE "+qParam)
		}
		if fromID := strings.TrimSpace(f.FromUserID); fromID != "" {
			where = append(where, "m.sender_user_id="+addArg(fromID))
		}
		if conv := strings.TrimSpace(f.ConversationID); conv != "" {
			if conv == "general" || conv == "everyone" {
				where = append(where, "m.conversation_id IS NULL")
			} else {
				where = append(where, "m.conversation_id="+addArg(conv))
			}
		}
		if mentionID := strings.TrimSpace(f.MentionsUserID); mentionID != "" {
			mParam := addArg(mentionID)
			where = append(where, `EXISTS (SELECT 1 FROM jsonb_array_elements(m.content) span WHERE span->>'user_id'=`+mParam+`)`)
		}
		switch strings.ToLower(strings.TrimSpace(f.Has)) {
		case "":
		case "image", "picture":
			where = append(where, `EXISTS (SELECT 1 FROM space_message_attachments a WHERE a.message_id=m.id AND a.lifecycle_state='ready' AND a.mime_type LIKE 'image/%')`)
		case "video":
			where = append(where, `EXISTS (SELECT 1 FROM space_message_attachments a WHERE a.message_id=m.id AND a.lifecycle_state='ready' AND a.mime_type LIKE 'video/%')`)
		case "audio", "sound":
			where = append(where, `EXISTS (SELECT 1 FROM space_message_attachments a WHERE a.message_id=m.id AND a.lifecycle_state='ready' AND a.mime_type LIKE 'audio/%')`)
		case "file":
			where = append(where, `EXISTS (SELECT 1 FROM space_message_attachments a WHERE a.message_id=m.id AND a.lifecycle_state='ready')`)
		case "link":
			where = append(where, `m.content::text ~* 'https?://'`)
		case "forward":
			where = append(where, `(m.forwarded_from_message_id IS NOT NULL OR m.forwarded_from_preview<>'')`)
		case "sticker":
			where = append(where, `m.content::text LIKE '%"type":"sticker"%'`)
		case "poll":
			where = append(where, `m.content::text LIKE '%"type":"poll"%'`)
		default:
			return ErrSpaceInvalid
		}
		if f.Before != nil {
			where = append(where, "m.created_at < "+addArg(f.Before.UTC()))
		}
		if f.After != nil {
			where = append(where, "m.created_at >= "+addArg(f.After.UTC()))
		}
		if f.Pinned != nil && *f.Pinned {
			where = append(where, "m.pinned_at IS NOT NULL")
		}
		switch strings.ToLower(strings.TrimSpace(f.AuthorKind)) {
		case "":
		case "person":
			where = append(where, "m.sender_kind='person' AND COALESCE(m.client_nonce,'') NOT LIKE 'bmen_pub_%'")
		case "bot":
			where = append(where, "COALESCE(m.client_nonce,'') LIKE 'bmen_pub_%'")
		default:
			return ErrSpaceInvalid
		}
		whereSQL := strings.Join(where, " AND ")
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_messages m WHERE `+whereSQL, args...).Scan(&total); err != nil {
			return err
		}
		orderSQL := "m.seq DESC"
		if f.Sort != "newest" && tsQuery != "" {
			orderSQL = rankExpr + " DESC, m.seq DESC"
		}
		limitParam := addArg(f.Limit + 1)
		offsetParam := addArg(f.Offset)
		rows, err := tx.QueryContext(ctx, `SELECT `+spaceMessageColumns+` FROM space_messages m
			LEFT JOIN users u ON u.id=m.sender_user_id
			WHERE `+whereSQL+`
			ORDER BY `+orderSQL+` LIMIT `+limitParam+` OFFSET `+offsetParam, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceMessage
			if err := scanSpaceMessage(rows, &item); err != nil {
				rows.Close()
				return err
			}
			items = append(items, item)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(items) > f.Limit {
			hasMore = true
			items = items[:f.Limit]
		}
		channelIDs := make([]string, 0, len(items))
		for index := range items {
			channelIDs = append(channelIDs, items[index].ConversationID)
		}
		if err := loadMessageListTx(ctx, tx, items, userID); err != nil {
			return err
		}
		return noteRunPlacesTx(ctx, tx, spaceID, "channel", channelIDs)
	})
	return items, hasMore, total, err
}

type SharedFileItem struct {
	Attachment MessageAttachment `json:"attachment"`
	MessageID  string            `json:"message_id"`
	SenderID   string            `json:"sender_user_id"`
	SenderName string            `json:"sender_name"`
	CreatedAt  time.Time         `json:"created_at"`
}

type SharedLinkItem struct {
	URL        string    `json:"url"`
	MessageID  string    `json:"message_id"`
	SenderID   string    `json:"sender_user_id"`
	SenderName string    `json:"sender_name"`
	Preview    string    `json:"preview"`
	CreatedAt  time.Time `json:"created_at"`
}

var sharedURLPattern = regexp.MustCompile(`https?://[^\s<>"'\` + "`" + `\)\]]+`)

func (db *Database) ChannelSharedMedia(ctx context.Context, userID, spaceID, conversationID, kind, query, fromUserID string, limit, offset int) ([]SharedFileItem, []SharedLinkItem, error) {
	if limit < 1 || limit > 100 {
		limit = 40
	}
	if offset < 0 || offset > 5000 {
		offset = 0
	}
	files := []SharedFileItem{}
	links := []SharedLinkItem{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := threadAccessTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		q := strings.TrimSpace(query)
		from := strings.TrimSpace(fromUserID)
		if kind == "" || kind == "all" || kind == "files" {
			rows, err := tx.QueryContext(ctx, `SELECT a.id,a.space_id,COALESCE(a.message_id,''),a.file_id,a.upload_id,a.uploader_user_id,
				a.display_name,a.alt_text,a.spoiler,COALESCE(a.mime_type,''),COALESCE(a.size_bytes,0),a.lifecycle_state,a.created_at,
				m.id,m.sender_user_id,COALESCE(u.username,'Someone'),m.created_at
				FROM space_message_attachments a
				JOIN space_messages m ON m.id=a.message_id
				LEFT JOIN users u ON u.id=m.sender_user_id
				WHERE a.space_id=$1 AND COALESCE(m.conversation_id,'')=$2 AND a.lifecycle_state='ready'
				  AND `+threadSeenSQL("m", "$3")+`
				  AND ($4='' OR a.display_name ILIKE '%'||$4||'%')
				  AND ($5='' OR m.sender_user_id=$5)
				ORDER BY m.created_at DESC, a.created_at DESC LIMIT $6 OFFSET $7`,
				spaceID, conversationID, userID, q, from, limit, offset)
			if err != nil {
				return err
			}
			for rows.Next() {
				var it SharedFileItem
				if err := rows.Scan(
					&it.Attachment.ID, &it.Attachment.SpaceID, &it.Attachment.MessageID, &it.Attachment.FileID,
					&it.Attachment.UploadID, &it.Attachment.UploaderUserID, &it.Attachment.DisplayName,
					&it.Attachment.AltText, &it.Attachment.Spoiler, &it.Attachment.MIMEType, &it.Attachment.SizeBytes,
					&it.Attachment.LifecycleState, &it.Attachment.CreatedAt,
					&it.MessageID, &it.SenderID, &it.SenderName, &it.CreatedAt,
				); err != nil {
					rows.Close()
					return err
				}
				files = append(files, it)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
		if kind == "" || kind == "all" || kind == "links" {
			rows, err := tx.QueryContext(ctx, `SELECT m.id,m.sender_user_id,COALESCE(u.username,'Someone'),m.content::text,m.created_at
				FROM space_messages m
				LEFT JOIN users u ON u.id=m.sender_user_id
				WHERE m.space_id=$1 AND COALESCE(m.conversation_id,'')=$2
				  AND m.content::text ~* 'https?://'
				  AND `+threadSeenSQL("m", "$3")+`
				  AND ($4='' OR m.content::text ILIKE '%'||$4||'%')
				  AND ($5='' OR m.sender_user_id=$5)
				ORDER BY m.created_at DESC LIMIT $6 OFFSET $7`,
				spaceID, conversationID, userID, q, from, limit, offset)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var msgID, senderID, senderName, raw string
				var createdAt time.Time
				if err := rows.Scan(&msgID, &senderID, &senderName, &raw, &createdAt); err != nil {
					return err
				}
				plain := spaceSearchMessageText(raw)
				seen := map[string]bool{}
				for _, match := range sharedURLPattern.FindAllString(plain, 5) {
					clean := strings.TrimRight(match, ".,;:!?")
					if seen[clean] {
						continue
					}
					if q != "" && !strings.Contains(strings.ToLower(clean), strings.ToLower(q)) && !strings.Contains(strings.ToLower(plain), strings.ToLower(q)) {
						continue
					}
					seen[clean] = true
					links = append(links, SharedLinkItem{
						URL: clean, MessageID: msgID, SenderID: senderID,
						SenderName: senderName, Preview: plain, CreatedAt: createdAt,
					})
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	return files, links, err
}

// SpaceMessageByDate finds the first channel message on or after targetDate (UTC day boundary).
func (db *Database) SpaceMessageByDate(ctx context.Context, userID, spaceID, conversationID string, targetDate time.Time) (string, error) {
	var foundID string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := threadAccessTx(ctx, tx, userID, spaceID, conversationID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT m.id FROM space_messages m
			WHERE m.space_id=$1 AND COALESCE(m.conversation_id,'')=$2 AND m.thread_root_id IS NULL
			  AND NOT EXISTS (SELECT 1 FROM space_threads st WHERE st.root_message_id=m.id AND st.is_private)
			  AND m.created_at >= $3
			ORDER BY m.created_at ASC, m.seq ASC LIMIT 1`,
			spaceID, conversationID, targetDate.UTC()).Scan(&foundID)
		if errors.Is(err, sql.ErrNoRows) {
			// Fall back to latest message before that date if no message exists after it.
			err2 := tx.QueryRowContext(ctx, `SELECT m.id FROM space_messages m
				WHERE m.space_id=$1 AND COALESCE(m.conversation_id,'')=$2 AND m.thread_root_id IS NULL
				  AND NOT EXISTS (SELECT 1 FROM space_threads st WHERE st.root_message_id=m.id AND st.is_private)
				ORDER BY m.created_at DESC, m.seq DESC LIMIT 1`,
				spaceID, conversationID).Scan(&foundID)
			if errors.Is(err2, sql.ErrNoRows) {
				return nil
			}
			return err2
		}
		return err
	})
	return foundID, err
}

type SpaceSearchHit struct {
	Kind      string
	ID        string
	Title     string
	Text      string
	SpaceID   string
	SpaceName string
}

func (db *Database) SearchSpaces(ctx context.Context, userID, text, spaceID string, limit int) ([]SpaceSearchHit, error) {
	hits := []SpaceSearchHit{}
	query := spaceSearchQuery(text)
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var in []*memberAccess
		var err error
		if spaceID == "" {
			in, err = memberAccessesTx(ctx, tx, userID)
		} else {
			in = make([]*memberAccess, 1)
			in[0], err = memberAccessTx(ctx, tx, spaceID, userID)
		}
		if err != nil {
			return err
		}
		chats := newRunChats()
		mine, open, channels := []string{}, []string{}, []string{}
		for _, access := range in {
			if reads, err := chats.mayShowTx(ctx, tx, access.space.id); err != nil {
				return err
			} else if !reads {
				continue
			}
			mine = append(mine, access.space.id)
			if access.base.Has(PermissionMessagesRead) {
				open = append(open, access.space.id)
			}
			channels = append(channels, access.reads(ctx)...)
		}
		if query == "" {
			return nil
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT 'message',m.id,CASE WHEN m.conversation_id IS NULL THEN 'Space chat' ELSE COALESCE(NULLIF(c.title,''),'Conversation') END,m.content::text,m.space_id,s.name,COALESCE(m.conversation_id,'')
			FROM space_messages m JOIN spaces s ON s.id=m.space_id LEFT JOIN space_conversations c ON c.id=m.conversation_id
			CROSS JOIN to_tsquery('simple',$2) q
			WHERE m.search_tsv @@ q AND m.space_id=ANY($6) AND CASE WHEN m.conversation_id IS NULL THEN m.space_id=ANY($3) ELSE m.conversation_id=ANY($5) END
				AND `+threadSeenSQL("m", "$1")+`
			ORDER BY ts_rank_cd(m.search_tsv,q) DESC,m.created_at DESC,m.id LIMIT $4`,
			userID, query, pq.Array(open), limit, pq.Array(channels), pq.Array(mine))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var hit SpaceSearchHit
			var channelID string
			if err := rows.Scan(&hit.Kind, &hit.ID, &hit.Title, &hit.Text, &hit.SpaceID, &hit.SpaceName, &channelID); err != nil {
				return err
			}
			hit.Text = spaceSearchMessageText(hit.Text)
			hits = append(hits, hit)
			chats.show(hit.SpaceID, channelID)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		return chats.noteTx(ctx, tx)
	})
	return hits, err
}

func spaceSearchMessageText(raw string) string {
	var spans []MessageSpan
	if json.Unmarshal([]byte(raw), &spans) != nil {
		return ""
	}
	var text strings.Builder
	for _, span := range spans {
		switch {
		case span.Text != "":
			text.WriteString(span.Text)
		case span.RoleID != "" && span.Label != "":
			text.WriteString("@" + strings.TrimPrefix(span.Label, "@"))
		case span.Label != "":
			text.WriteString(span.Label)
		}
	}
	return strings.TrimSpace(text.String())
}
