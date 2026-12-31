package db

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/misty-org/misty-server/internal/wordfilter"

	"github.com/lib/pq"
)

type SpaceActorRef struct {
	Kind   string `json:"kind"`
	UserID string `json:"user_id,omitempty"`
}

type SpaceConversationParticipant struct {
	SpaceActorRef
	Name     string    `json:"name"`
	Email    string    `json:"email,omitempty"`
	JoinedAt time.Time `json:"joined_at"`
}

type SpaceConversation struct {
	ID                 string                         `json:"id"`
	SpaceID            string                         `json:"space_id"`
	Title              string                         `json:"title"`
	Topic              string                         `json:"topic,omitempty"`
	Kind               string                         `json:"kind"`
	Audience           string                         `json:"audience"`
	AvatarVersion      int64                          `json:"avatar_version,omitempty"`
	UserLimit          int                            `json:"user_limit,omitempty"`
	VoiceStatus        string                         `json:"voice_status,omitempty"`
	IsAnnouncement     bool                           `json:"is_announcement,omitempty"`
	ForumGuidelines    string                         `json:"forum_guidelines,omitempty"`
	ForumRequireTag    bool                           `json:"forum_require_tag,omitempty"`
	ForumDefaultLayout string                         `json:"forum_default_layout,omitempty"`
	ForumTags          []SpaceForumTag                `json:"forum_tags,omitempty"`
	ArchivedAt         *time.Time                     `json:"archived_at,omitempty"`
	ArchivedByID       *string                        `json:"archived_by_user_id,omitempty"`
	CreatedByUserID    string                         `json:"created_by_user_id"`
	VisibleToSpace     bool                           `json:"visible_to_space"`
	CategoryID         *string                        `json:"category_id"`
	Position           int                            `json:"position"`
	Participants       []SpaceConversationParticipant `json:"participants"`
	Overwrites         []SpaceConversationOverwrite   `json:"overwrites"`
	Permissions        []string                       `json:"permissions"`
	UnreadCount        int64                          `json:"unread_count"`
	MentionCount       int64                          `json:"mention_count"`
	Joined             bool                           `json:"joined"`
	MemberCount        int                            `json:"member_count,omitempty"`
	LastMessageAt      *time.Time                     `json:"last_message_at,omitempty"`
	LeftUserID         *string                        `json:"left_user_id"`
	LeftName           string                         `json:"left_name,omitempty"`
	LeftAt             *time.Time                     `json:"left_at"`
	CreatedAt          time.Time                      `json:"created_at"`
	UpdatedAt          time.Time                      `json:"updated_at"`
}

func normalizeConversationTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > 80 {
		return "", ErrSpaceInvalid
	}
	if !wordfilter.Allows(title) {
		return "", ErrContentNotAllowed
	}
	return title, nil
}

func normalizeConversationTopic(topic string) (string, error) {
	topic = strings.TrimSpace(topic)
	if utf8.RuneCountInString(topic) > 500 {
		return "", ErrSpaceInvalid
	}
	if topic != "" && !wordfilter.Allows(topic) {
		return "", ErrContentNotAllowed
	}
	return topic, nil
}

func requireSpaceConversationMemberTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) error {
	if conversationID == "" {
		return ErrSpaceForbidden
	}
	return requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesRead)
}

// loadParticipantsTx fills in who joined each text/private conversation, or who can see each voice channel.
func loadParticipantsTx(ctx context.Context, tx *sql.Tx, access *spaceAccess, conversations ...*SpaceConversation) error {
	if len(conversations) == 0 {
		return nil
	}
	readers := access.readers()
	joinedIDs := []string{}
	needVoiceSpaceMembers := false
	for _, conversation := range conversations {
		conversation.Participants = []SpaceConversationParticipant{}
		if conversation.VisibleToSpace && conversation.Kind == ChannelKindVoice {
			needVoiceSpaceMembers = true
		} else {
			joinedIDs = append(joinedIDs, conversation.ID)
		}
	}
	var (
		rows *sql.Rows
		err  error
	)
	if needVoiceSpaceMembers {
		rows, err = tx.QueryContext(ctx, `SELECT '',sm.user_id,u.username,u.email,sm.joined_at
			FROM space_members sm JOIN users u ON u.id=sm.user_id WHERE sm.space_id=$1
			UNION ALL SELECT cm.conversation_id,cm.user_id,u.username,u.email,cm.joined_at
			FROM space_conversation_members cm JOIN users u ON u.id=cm.user_id WHERE cm.conversation_id=ANY($2)
			ORDER BY 3,4`, conversations[0].SpaceID, pq.Array(joinedIDs))
	} else {
		rows, err = tx.QueryContext(ctx, `SELECT cm.conversation_id,cm.user_id,u.username,u.email,cm.joined_at
			FROM space_conversation_members cm JOIN users u ON u.id=cm.user_id WHERE cm.conversation_id=ANY($1)
			ORDER BY u.username,u.email`, pq.Array(joinedIDs))
	}
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var in string
		participant := SpaceConversationParticipant{SpaceActorRef: SpaceActorRef{Kind: "person"}}
		if err := rows.Scan(&in, &participant.UserID, &participant.Name, &participant.Email, &participant.JoinedAt); err != nil {
			return err
		}
		for _, conversation := range conversations {
			reads, known := readers[conversation.ID]
			switch {
			case in == conversation.ID:
				if !conversation.VisibleToSpace || !known || reads[participant.UserID] {
					conversation.Participants = append(conversation.Participants, participant)
				}
			case in == "" && conversation.VisibleToSpace && conversation.Kind == ChannelKindVoice && (!known || reads[participant.UserID]):
				conversation.Participants = append(conversation.Participants, participant)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, conversation := range conversations {
		conversation.MemberCount = len(conversation.Participants)
	}
	return nil
}

const spaceUnreadCap = 100

const conversationColumns = `c.id,c.space_id,c.title,c.topic,c.kind,c.audience,c.avatar_version,c.user_limit,c.voice_status,c.is_announcement,c.forum_guidelines,c.forum_require_tag,c.forum_default_layout,c.archived_at,c.archived_by_user_id,COALESCE(c.created_by_user_id,''),c.visible_to_space,
	CASE WHEN c.audience='space' THEN c.category_id ELSE cm.category_id END,
	CASE WHEN c.audience='space' THEN c.position ELSE COALESCE(cm.position,0) END,
	c.left_user_id,COALESCE(lu.username,''),c.left_at,c.created_at,c.updated_at`

func conversationFields(item *SpaceConversation) []any {
	return []any{&item.ID, &item.SpaceID, &item.Title, &item.Topic, &item.Kind, &item.Audience, &item.AvatarVersion, &item.UserLimit, &item.VoiceStatus, &item.IsAnnouncement, &item.ForumGuidelines, &item.ForumRequireTag, &item.ForumDefaultLayout, &item.ArchivedAt, &item.ArchivedByID, &item.CreatedByUserID,
		&item.VisibleToSpace, &item.CategoryID, &item.Position, &item.LeftUserID, &item.LeftName, &item.LeftAt,
		&item.CreatedAt, &item.UpdatedAt}
}

func (db *Database) SpaceConversations(ctx context.Context, userID, spaceID string) ([]SpaceConversation, error) {
	items, _, _, err := db.spaceConversations(ctx, userID, spaceID, false)
	return items, err
}

func (db *Database) SpaceConversationsWithUnread(ctx context.Context, userID, spaceID string) ([]SpaceConversation, int64, error) {
	items, unread, _, err := db.spaceConversations(ctx, userID, spaceID, true)
	return items, unread, err
}

func (db *Database) SpaceConversationsWithCounts(ctx context.Context, userID, spaceID string) ([]SpaceConversation, int64, int64, error) {
	return db.spaceConversations(ctx, userID, spaceID, true)
}

func (db *Database) spaceConversations(ctx context.Context, userID, spaceID string, withUnread bool) ([]SpaceConversation, int64, int64, error) {
	items := []SpaceConversation{}
	var everyoneUnread, everyoneMentions int64
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		unread, mentions, args := `0`, `0`, []any{spaceID, userID}
		if withUnread {
			args = append(args, spaceUnreadCap)
			unread = `CASE WHEN cm.user_id IS NULL THEN 0 ELSE (SELECT count(*) FROM (SELECT 1 FROM space_messages m
				WHERE m.space_id=c.space_id AND m.conversation_id=c.id AND m.sender_user_id<>$2 AND m.thread_root_id IS NULL
				  AND m.seq>COALESCE((SELECT r.read_message_seq FROM read_positions r
				      WHERE r.place_id=c.id AND r.user_id=$2),0)
				  AND m.created_at>=cm.joined_at
				LIMIT $3) unread) END`
			mentions = `CASE WHEN cm.user_id IS NULL THEN 0 ELSE (SELECT count(*) FROM (SELECT 1 FROM space_messages m
				WHERE m.space_id=c.space_id AND m.conversation_id=c.id AND m.sender_user_id<>$2 AND m.thread_root_id IS NULL AND NOT m.silent
				  AND m.seq>COALESCE((SELECT r.read_message_seq FROM read_positions r
				      WHERE r.place_id=c.id AND r.user_id=$2),0)
				  AND m.created_at>=cm.joined_at
				  AND (c.audience IN ('direct','group')
				    OR EXISTS (SELECT 1 FROM jsonb_array_elements(m.content) span WHERE span->>'user_id'=$2
				      OR (span->>'type'='mention' AND COALESCE(span->>'user_id','')='' AND COALESCE(span->>'role_id','')='' AND lower(COALESCE(span->>'label','')) IN ('everyone','channel','here'))
				      OR EXISTS (SELECT 1 FROM space_member_roles r WHERE r.space_id=$1 AND r.user_id=$2 AND r.role_id::text=span->>'role_id'))
				    OR (m.reply_notify AND EXISTS (SELECT 1 FROM space_messages orig WHERE orig.id=m.reply_to_message_id AND orig.sender_user_id=$2)))
				LIMIT $3) mentioned) END`
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+conversationColumns+`,`+unread+`,`+mentions+`,
			(c.kind='voice' OR cm.user_id IS NOT NULL),
			(SELECT MAX(m.created_at) FROM space_messages m WHERE m.conversation_id=c.id AND m.thread_root_id IS NULL)
			FROM space_conversations c
			LEFT JOIN space_conversation_members cm ON cm.conversation_id=c.id AND cm.user_id=$2
			LEFT JOIN users lu ON lu.id=c.left_user_id
			WHERE c.space_id=$1 AND (c.audience='space' OR cm.user_id=$2) AND (c.audience NOT IN ('direct','group') OR cm.hidden_at IS NULL)
			  AND NOT misty_run_hides('channel',c.id,$2)
			ORDER BY c.updated_at DESC,c.id`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceConversation
			if err := rows.Scan(append(conversationFields(&item), &item.UnreadCount, &item.MentionCount, &item.Joined, &item.LastMessageAt)...); err != nil {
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
		readable := items[:0]
		for _, item := range items {
			if err := fillConversationAccessTx(ctx, tx, access, &item); err != nil {
				return err
			}
			if !slices.Contains(item.Permissions, PermissionMessagesRead) {
				continue
			}
			readable = append(readable, item)
		}
		items = readable
		ids := make([]string, 0, len(items))
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		if err := noteRunPlacesTx(ctx, tx, spaceID, "channel", ids); err != nil {
			return err
		}
		shown := make([]*SpaceConversation, len(items))
		for index := range items {
			shown[index] = &items[index]
		}
		if err := loadParticipantsTx(ctx, tx, access.space, shown...); err != nil {
			return err
		}
		if err := loadForumTagsTx(ctx, tx, shown...); err != nil {
			return err
		}
		if !withUnread || !access.base.Has(PermissionMessagesRead) {
			return nil
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM space_messages m
			JOIN space_members sm ON sm.space_id=m.space_id AND sm.user_id=$2
			WHERE m.space_id=$1 AND m.conversation_id IS NULL AND m.sender_user_id<>$2 AND m.thread_root_id IS NULL
			  AND m.seq>sm.read_message_seq AND m.created_at>=sm.joined_at
			LIMIT $3) unread`, spaceID, userID, spaceUnreadCap).Scan(&everyoneUnread); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM space_messages m
			JOIN space_members sm ON sm.space_id=m.space_id AND sm.user_id=$2
			WHERE m.space_id=$1 AND m.conversation_id IS NULL AND m.sender_user_id<>$2 AND m.thread_root_id IS NULL AND NOT m.silent
			  AND m.seq>sm.read_message_seq AND m.created_at>=sm.joined_at
			  AND (EXISTS (SELECT 1 FROM jsonb_array_elements(m.content) span WHERE span->>'user_id'=$2
			      OR (span->>'type'='mention' AND COALESCE(span->>'user_id','')='' AND COALESCE(span->>'role_id','')='' AND lower(COALESCE(span->>'label','')) IN ('everyone','channel','here'))
			      OR EXISTS (SELECT 1 FROM space_member_roles r WHERE r.space_id=$1 AND r.user_id=$2 AND r.role_id::text=span->>'role_id'))
			    OR (m.reply_notify AND EXISTS (SELECT 1 FROM space_messages orig WHERE orig.id=m.reply_to_message_id AND orig.sender_user_id=$2)))
			LIMIT $3) mentioned`, spaceID, userID, spaceUnreadCap).Scan(&everyoneMentions)
	})
	return items, everyoneUnread, everyoneMentions, err
}

func normalizeSpaceActorRefs(values []SpaceActorRef) []SpaceActorRef {
	seen := map[string]bool{}
	out := make([]SpaceActorRef, 0, len(values))
	for _, value := range values {
		value.Kind, value.UserID = strings.TrimSpace(value.Kind), strings.TrimSpace(value.UserID)
		if value.Kind == "person" && value.UserID != "" && !seen[value.UserID] {
			seen[value.UserID] = true
			out = append(out, value)
		}
	}
	return out
}

func validateSpaceActorRefsTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, refs []SpaceActorRef) error {
	for _, ref := range refs {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_members WHERE space_id=$1 AND user_id=$2)`, spaceID, ref.UserID).Scan(&exists); err != nil || !exists {
			return ErrSpaceInvalid
		}
	}
	return nil
}
