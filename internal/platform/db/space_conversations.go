package db

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type SpaceActorRef struct {
	Kind    string `json:"kind"`
	UserID  string `json:"user_id,omitempty"`
	AgentID string `json:"agent_id,omitempty"`
}

type SpaceConversationParticipant struct {
	SpaceActorRef
	Name     string    `json:"name"`
	Email    string    `json:"email,omitempty"`
	JoinedAt time.Time `json:"joined_at"`
}

type SpaceConversation struct {
	ID                      string                         `json:"id"`
	SpaceID                 string                         `json:"space_id"`
	Title                   string                         `json:"title"`
	Kind                    string                         `json:"kind"`
	Audience                string                         `json:"audience"`
	AgentID                 *string                        `json:"agent_id"`
	ProjectID               *string                        `json:"project_id"`
	ProjectName             string                         `json:"project_name,omitempty"`
	ProjectMember           *bool                          `json:"project_member,omitempty"`
	AgentUnavailable        string                         `json:"agent_unavailable,omitempty"`
	Readable                bool                           `json:"readable"`
	CreatedByUserID         string                         `json:"created_by_user_id"`
	VisibleToSpace          bool                           `json:"visible_to_space"`
	CategoryID              *string                        `json:"category_id"`
	Position                int                            `json:"position"`
	Participants            []SpaceConversationParticipant `json:"participants"`
	Overwrites              []SpaceConversationOverwrite   `json:"overwrites"`
	Permissions             []string                       `json:"permissions"`
	UnreadCount             int64                          `json:"unread_count"`
	LeftUserID              *string                        `json:"left_user_id"`
	LeftName                string                         `json:"left_name,omitempty"`
	LeftAt                  *time.Time                     `json:"left_at"`
	IsOrchestrator          bool                           `json:"is_orchestrator,omitempty"`
	RepositoryURL           *string                        `json:"repository_url,omitempty"`
	RepositoryDefaultBranch *string                        `json:"repository_default_branch,omitempty"`
	RepositoryKey           string                         `json:"repository_key,omitempty"`
	ArchivedAt              *time.Time                     `json:"archived_at,omitempty"`
	CreatedAt               time.Time                      `json:"created_at"`
	UpdatedAt               time.Time                      `json:"updated_at"`
}

func normalizeConversationTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > 80 {
		return "", ErrSpaceInvalid
	}
	return title, nil
}

func requireSpaceConversationMemberTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) error {
	if conversationID == "" {
		return ErrSpaceForbidden
	}
	return requireSpaceChannelPermissionTx(ctx, tx, userID, spaceID, conversationID, PermissionMessagesRead)
}

func loadSpaceConversationParticipantsTx(ctx context.Context, tx *sql.Tx, conversation *SpaceConversation) error {
	return loadSpaceConversationParticipantsForTx(ctx, tx, conversation, nil)
}

func loadSpaceConversationParticipantsForTx(ctx context.Context, tx *sql.Tx, conversation *SpaceConversation, readers map[string]map[string]bool) error {
	if err := loadAllSpaceConversationParticipantsTx(ctx, tx, conversation); err != nil {
		return err
	}
	if !rolesApply(conversation.Audience) {
		return nil
	}
	if readers == nil {
		var err error
		if readers, err = channelReadersTx(ctx, tx, conversation.SpaceID); err != nil {
			return err
		}
	}
	channelReaders, ok := readers[conversation.ID]
	if !ok {
		return nil
	}
	participants := []SpaceConversationParticipant{}
	for _, participant := range conversation.Participants {
		if channelReaders[participant.UserID] {
			participants = append(participants, participant)
		}
	}
	conversation.Participants = participants
	return nil
}

func loadAllSpaceConversationParticipantsTx(ctx context.Context, tx *sql.Tx, conversation *SpaceConversation) error {
	conversation.Participants = []SpaceConversationParticipant{}
	query := `SELECT cm.user_id,u.username,u.email,cm.joined_at
		FROM space_conversation_members cm JOIN users u ON u.id=cm.user_id
		WHERE cm.conversation_id=$1 ORDER BY u.username`
	if conversation.VisibleToSpace {
		query = `SELECT sm.user_id,u.username,u.email,sm.joined_at
			FROM space_members sm JOIN users u ON u.id=sm.user_id
			WHERE sm.space_id=$1 ORDER BY u.username,u.email`
	}
	argument := conversation.ID
	arguments := []any{argument}
	if conversation.VisibleToSpace {
		argument = conversation.SpaceID
		arguments = []any{argument}
	}
	rows, err := tx.QueryContext(ctx, query, arguments...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		participant := SpaceConversationParticipant{SpaceActorRef: SpaceActorRef{Kind: "person"}}
		if err := rows.Scan(&participant.UserID, &participant.Name, &participant.Email, &participant.JoinedAt); err != nil {
			return err
		}
		conversation.Participants = append(conversation.Participants, participant)
	}
	return rows.Err()
}

const spaceUnreadCap = 100

const conversationColumns = `c.id,c.space_id,c.title,c.kind,c.audience,c.agent_id,COALESCE(c.created_by_user_id,''),c.visible_to_space,
	CASE WHEN c.audience='space' THEN c.category_id ELSE cm.category_id END,
	CASE WHEN c.audience='space' THEN c.position ELSE COALESCE(cm.position,0) END,
	c.left_user_id,COALESCE(lu.username,''),c.left_at,c.is_orchestrator,c.archived_at,c.created_at,c.updated_at`

func conversationFields(item *SpaceConversation) []any {
	return []any{&item.ID, &item.SpaceID, &item.Title, &item.Kind, &item.Audience, &item.AgentID, &item.CreatedByUserID,
		&item.VisibleToSpace, &item.CategoryID, &item.Position, &item.LeftUserID, &item.LeftName, &item.LeftAt,
		&item.IsOrchestrator, &item.ArchivedAt, &item.CreatedAt, &item.UpdatedAt}
}

func (db *Database) SpaceConversations(ctx context.Context, userID, spaceID string) ([]SpaceConversation, error) {
	items, _, err := db.spaceConversations(ctx, userID, spaceID, false)
	return items, err
}

func (db *Database) SpaceConversationsWithUnread(ctx context.Context, userID, spaceID string) ([]SpaceConversation, int64, error) {
	return db.spaceConversations(ctx, userID, spaceID, true)
}

func (db *Database) spaceConversations(ctx context.Context, userID, spaceID string, withUnread bool) ([]SpaceConversation, int64, error) {
	items := []SpaceConversation{}
	var everyoneUnread int64
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		unread, args := `0`, []any{spaceID, userID}
		if withUnread {
			args = append(args, spaceUnreadCap)
			unread = `(SELECT count(*) FROM (SELECT 1 FROM space_messages m
				WHERE m.space_id=c.space_id AND m.conversation_id=c.id AND m.sender_user_id<>$2 AND m.thread_root_id IS NULL
				  AND m.seq>COALESCE((SELECT r.read_message_seq FROM space_conversation_reads r
				      WHERE r.conversation_id=c.id AND r.user_id=$2),0)
				  AND (cm.joined_at IS NULL OR m.created_at>=cm.joined_at)
				LIMIT $3) unread)`
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+conversationColumns+`,`+unread+`
			FROM space_conversations c
			LEFT JOIN space_conversation_members cm ON cm.conversation_id=c.id AND cm.user_id=$2
			LEFT JOIN users lu ON lu.id=c.left_user_id
			WHERE c.space_id=$1 AND (c.audience='space' OR cm.user_id=$2) AND (c.audience<>'direct' OR cm.hidden_at IS NULL)
			ORDER BY c.updated_at DESC,c.id`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var item SpaceConversation
			if err := rows.Scan(append(conversationFields(&item), &item.UnreadCount)...); err != nil {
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
			if err := fillAgentChannelTx(ctx, tx, userID, &item); err != nil {
				return err
			}
			readable = append(readable, item)
		}
		items = readable
		readers, err := channelReadersTx(ctx, tx, spaceID)
		if err != nil {
			return err
		}
		for index := range items {
			if err := loadSpaceConversationParticipantsForTx(ctx, tx, &items[index], readers); err != nil {
				return err
			}
		}
		if !withUnread || !access.base.Has(PermissionMessagesRead) {
			return nil
		}
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM space_messages m
			JOIN space_members sm ON sm.space_id=m.space_id AND sm.user_id=$2
			WHERE m.space_id=$1 AND m.conversation_id IS NULL AND m.sender_user_id<>$2 AND m.thread_root_id IS NULL
			  AND m.seq>sm.read_message_seq AND m.created_at>=sm.joined_at
			LIMIT $3) unread`, spaceID, userID, spaceUnreadCap).Scan(&everyoneUnread)
	})
	return items, everyoneUnread, err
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
