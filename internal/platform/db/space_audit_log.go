package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/misty-org/misty-server/internal/spaces"
)

type AuditLogEntry struct {
	ID          int64     `json:"id"`
	EventType   string    `json:"event_type"`
	Category    string    `json:"category"`
	ActorUserID string    `json:"actor_user_id,omitempty"`
	ActorName   string    `json:"actor_name"`
	EntityID    string    `json:"entity_id,omitempty"`
	Summary     string    `json:"summary"`
	CreatedAt   time.Time `json:"created_at"`
}

type AuditLogQuery struct {
	ActorUserID string
	Category    string
	Action      string
	Before      int64
	Limit       int
}

var auditEventTypesByCategory = map[string][]string{
	"space": {
		"space.created", "space.updated", "space.deletion_requested", "owner.transferred",
		"emoji.created", "emoji.deleted", "sticker.created", "sticker.deleted",
		"welcome.updated", "onboarding.updated",
	},
	"roles": {
		"role.created", "role.updated", "role.deleted", "member.roles_updated",
	},
	"channels": {
		"conversation.created", "conversation.updated", "conversation.deleted", "conversation.removed",
		"conversation.archived", "conversation.unarchived", "conversation.member_joined", "conversation.member_left",
		"category.created", "category.updated", "category.deleted", "thread.updated",
	},
	"members": {
		"member.joined", "member.removed", "member.left", "member.banned", "member.unbanned",
		"member.timed_out", "member.timeout_cleared",
	},
	"invites": {
		"invitation.created", "invitation.revoked", "invite_link.created", "invite_link.revoked",
	},
	"messages": {
		"message.deleted", "message.bulk_deleted", "message.pinned", "message.unpinned", "poll.deleted",
	},
	"moderation": {
		"report.settled", "member.banned", "member.unbanned", "member.timed_out", "member.timeout_cleared",
		"automod.created", "automod.updated", "automod.deleted", "automod.triggered",
	},
}

func allAuditEventTypes() []string {
	seen := map[string]bool{}
	out := []string{}
	for _, list := range auditEventTypesByCategory {
		for _, item := range list {
			if !seen[item] {
				seen[item] = true
				out = append(out, item)
			}
		}
	}
	return out
}

func auditCategoryFor(eventType string) string {
	switch {
	case strings.HasPrefix(eventType, "role.") || eventType == "member.roles_updated":
		return "roles"
	case strings.HasPrefix(eventType, "conversation.") || strings.HasPrefix(eventType, "category.") || strings.HasPrefix(eventType, "thread."):
		return "channels"
	case strings.HasPrefix(eventType, "invitation.") || strings.HasPrefix(eventType, "invite_link."):
		return "invites"
	case strings.HasPrefix(eventType, "message.") || strings.HasPrefix(eventType, "poll."):
		return "messages"
	case strings.HasPrefix(eventType, "report.") || strings.HasPrefix(eventType, "automod.") ||
		eventType == "member.banned" || eventType == "member.unbanned" ||
		eventType == "member.timed_out" || eventType == "member.timeout_cleared":
		return "moderation"
	case strings.HasPrefix(eventType, "member."):
		return "members"
	default:
		return "space"
	}
}

func auditSummaryFor(eventType string, rawPayload []byte) string {
	payload := map[string]any{}
	_ = json.Unmarshal(rawPayload, &payload)
	str := func(key string) string {
		if v, ok := payload[key].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	switch eventType {
	case "space.updated":
		if n := str("name"); n != "" {
			return "Renamed Space to " + n
		}
		if n := str("general_channel_name"); n != "" {
			return "Renamed main channel to #" + n
		}
		return "Updated Space settings"
	case "owner.transferred":
		return "Transferred Space ownership"
	case "role.created":
		if n := str("name"); n != "" {
			return "Created role " + n
		}
		return "Created a role"
	case "role.updated":
		if n := str("name"); n != "" {
			return "Updated role " + n
		}
		return "Updated a role"
	case "role.deleted":
		return "Deleted a role"
	case "member.roles_updated":
		return "Updated member roles"
	case "conversation.created", "conversation.updated":
		verb := "Updated channel"
		if eventType == "conversation.created" {
			verb = "Created channel"
		}
		if t := str("title"); t != "" {
			return verb + " #" + t
		}
		return verb
	case "conversation.deleted", "conversation.removed":
		return "Deleted a channel"
	case "conversation.archived":
		return "Archived a channel"
	case "conversation.unarchived":
		return "Unarchived a channel"
	case "conversation.member_joined":
		return "Joined a channel"
	case "conversation.member_left":
		return "Left a channel"
	case "thread.updated":
		if s := str("state"); s == "locked" {
			return "Locked a thread"
		} else if s == "closed" {
			return "Closed a thread"
		}
		if n := str("name"); n != "" {
			return "Updated thread \"" + n + "\""
		}
		return "Updated a thread"
	case "message.deleted":
		return "Deleted a message"
	case "message.bulk_deleted":
		return "Bulk deleted messages"
	case "message.pinned":
		return "Pinned a message"
	case "message.unpinned":
		return "Unpinned a message"
	case "report.settled":
		if s := str("status"); s != "" {
			return "Settled a report (" + s + ")"
		}
		return "Settled a report"
	case "member.banned":
		if r := str("reason"); r != "" {
			return "Banned a member: " + r
		}
		return "Banned a member"
	case "member.unbanned":
		return "Unbanned a member"
	case "member.timed_out":
		return "Timed out a member"
	case "member.timeout_cleared":
		return "Ended a member timeout"
	case "member.removed":
		return "Removed a member"
	case "member.joined":
		return "Joined the Space"
	case "automod.triggered":
		if r := str("rule_name"); r != "" {
			return "Auto-moderation rule triggered: " + r
		}
		return "Auto-moderation rule triggered"
	case "automod.created":
		return "Created an auto-moderation rule"
	case "automod.updated":
		return "Updated an auto-moderation rule"
	case "automod.deleted":
		return "Deleted an auto-moderation rule"
	case "invite_link.created":
		return "Created an invite link"
	case "invite_link.revoked":
		return "Revoked an invite link"
	case "emoji.created":
		return "Added a custom emoji"
	case "emoji.deleted":
		return "Deleted a custom emoji"
	case "sticker.created":
		return "Added a sticker"
	case "sticker.deleted":
		return "Deleted a sticker"
	default:
		return strings.ReplaceAll(eventType, ".", " ")
	}
}

// SpaceAuditLog returns administrative and moderation events for a Space without leaking DMs, private threads, or unread private channels.
func (db *Database) SpaceAuditLog(ctx context.Context, userID, spaceID string, q AuditLogQuery) ([]AuditLogEntry, error) {
	if q.Limit < 1 || q.Limit > 100 {
		q.Limit = 50
	}
	allowedTypes := allAuditEventTypes()
	if cat := strings.TrimSpace(q.Category); cat != "" && cat != "all" {
		list, ok := auditEventTypesByCategory[cat]
		if !ok {
			return nil, ErrSpaceInvalid
		}
		allowedTypes = list
	}
	if act := strings.TrimSpace(q.Action); act != "" {
		allowedTypes = []string{act}
	}
	entries := []AuditLogEntry{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		access, err := memberAccessTx(ctx, tx, spaceID, userID)
		if err != nil {
			return err
		}
		if !access.owner && !access.base.Has(PermissionAdministrator) && !access.base.Has(spaces.PermissionAuditLogView) {
			return ErrSpaceForbidden
		}
		rows, err := tx.QueryContext(ctx, `SELECT e.id,e.event_type,COALESCE(e.actor_user_id,''),COALESCE(u.username,'System'),
			COALESCE(e.entity_id,''),e.payload,e.created_at
			FROM space_events e
			LEFT JOIN users u ON u.id=e.actor_user_id
			LEFT JOIN space_conversations c ON c.id=NULLIF(e.payload->>'conversation_id','')
			WHERE e.space_id=$1
			  AND e.event_type=ANY($2)
			  AND NOT (e.payload ? 'viewer_user_id')
			  AND ($3='' OR e.actor_user_id=$3)
			  AND ($4::bigint=0 OR e.id<$4::bigint)
			  AND (c.id IS NULL OR (c.audience='space' AND `+conversationReadableSQL("c.id", "$5")+`))
			ORDER BY e.id DESC LIMIT $6`,
			spaceID, pq.Array(allowedTypes), strings.TrimSpace(q.ActorUserID), q.Before, userID, q.Limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it AuditLogEntry
			var raw []byte
			if err := rows.Scan(&it.ID, &it.EventType, &it.ActorUserID, &it.ActorName, &it.EntityID, &raw, &it.CreatedAt); err != nil {
				return err
			}
			it.Category = auditCategoryFor(it.EventType)
			it.Summary = auditSummaryFor(it.EventType, raw)
			entries = append(entries, it)
		}
		return rows.Err()
	})
	return entries, err
}
