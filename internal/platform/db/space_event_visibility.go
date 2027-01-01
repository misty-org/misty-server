package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

func spaceEventVisibleToUserTx(ctx context.Context, tx *sql.Tx, userID string, event SpaceEvent, permissionCache map[string]bool) (bool, error) {
	permission := ""
	switch {
	case strings.HasPrefix(event.EventType, "read."):
		return event.ActorUserID != "" && event.ActorUserID == userID, nil
	case event.EventType == "conversation.removed":
		var payload struct {
			UserID string `json:"user_id"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return false, err
		}
		return payload.UserID == userID, nil
	case strings.HasPrefix(event.EventType, "message."), strings.HasPrefix(event.EventType, "conversation."), strings.HasPrefix(event.EventType, "thread."):
		var payload struct {
			ConversationID     string   `json:"conversation_id"`
			ParticipantUserIDs []string `json:"participant_user_ids"`
			ViewerUserID       string   `json:"viewer_user_id"`
			ThreadRootID       string   `json:"thread_root_id"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return false, err
		}
		if payload.ViewerUserID != "" && payload.ViewerUserID != userID {
			return false, nil
		}
		// A message in a private thread names who hears of it, but they may have been taken out since.
		if payload.ViewerUserID != "" && strings.HasPrefix(event.EventType, "message.") && event.EventType != "message.deleted" {
			sees, err := seesTx(ctx, tx, "thread", cmp.Or(payload.ThreadRootID, event.EntityID), userID)
			if err != nil || !sees {
				return false, err
			}
		}
		if payload.ConversationID == "" && strings.HasPrefix(event.EventType, "conversation.") {
			payload.ConversationID = event.EntityID
		}
		if event.EventType == "conversation.deleted" {
			visible := false
			for _, participantUserID := range payload.ParticipantUserIDs {
				if participantUserID == userID {
					visible = true
					break
				}
			}
			if !visible {
				return false, nil
			}
		} else if payload.ConversationID != "" {
			return conversationEventVisibleTx(ctx, tx, userID, event.SpaceID, payload.ConversationID, permissionCache)
		}
		permission = PermissionMessagesRead
	case event.EventType == "member.requested", event.EventType == "member.request_decided":
		return spaceModeratorTx(ctx, tx, event.SpaceID, userID)
	case strings.HasPrefix(event.EventType, "channel_category."):
		permission = PermissionMessagesRead
	case strings.HasPrefix(event.EventType, "library."):
		return event.ActorUserID != "" && event.ActorUserID == userID, nil
	case event.EventType == "project.mail_wake":
		var payload struct {
			OwnerUserID string `json:"owner_user_id"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return false, err
		}
		if payload.OwnerUserID == "" || payload.OwnerUserID != userID {
			return false, nil
		}
		return taskEventVisibleTx(ctx, tx, userID, event, permissionCache)
	case strings.HasPrefix(event.EventType, "task."), strings.HasPrefix(event.EventType, "task_comment."), strings.HasPrefix(event.EventType, "team."),
		strings.HasPrefix(event.EventType, "team_cycle."):
		return taskEventVisibleTx(ctx, tx, userID, event, permissionCache)
	case strings.HasPrefix(event.EventType, "task_inbox."), strings.HasPrefix(event.EventType, "task_favorites."),
		strings.HasPrefix(event.EventType, "task_subscription."):
		return personalTaskEvent(event, userID)
	case strings.HasPrefix(event.EventType, "project."), strings.HasPrefix(event.EventType, "task_view."), strings.HasPrefix(event.EventType, "task_resource."):
		return taskPlaceEventVisibleTx(ctx, tx, userID, event, permissionCache)
	case event.EventType == "artifact.deleted":
		// It says nothing but the ID of what is gone.
		return true, nil
	case event.EventType == "artifact.hidden":
		var payload struct {
			OwnerUserID string `json:"owner_user_id"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return false, err
		}
		return payload.OwnerUserID != userID, nil
	case strings.HasPrefix(event.EventType, "artifact."):
		// News from while it was open says nothing to the others once it is private.
		return artifactEventVisibleTx(ctx, tx, userID, event, permissionCache)
	case strings.HasPrefix(event.EventType, "artifact_comment."):
		var payload struct {
			ArtifactID string `json:"artifact_id"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.ArtifactID == "" {
			return false, err
		}
		event.EntityID = payload.ArtifactID
		return artifactEventVisibleTx(ctx, tx, userID, event, permissionCache)
	case event.EventType == SharedWorkspaceEvent, strings.HasPrefix(event.EventType, "shared_workspace."):
		return sharedWorkspaceEventVisibleTx(ctx, tx, userID, event, permissionCache)
	case spaceWideEvent(event.EventType):
		return true, nil
	default:
		return false, nil
	}
	key := event.SpaceID + "\x00" + permission
	if allowed, ok := permissionCache[key]; ok {
		return allowed, nil
	}
	allowed, err := hasSpacePermissionTx(ctx, tx, userID, event.SpaceID, permission)
	if err != nil && !errors.Is(err, ErrSpaceForbidden) { // one person who may not hear it doesn't keep it from the others
		return false, err
	}
	permissionCache[key] = allowed
	return allowed, nil
}

func artifactEventVisibleTx(ctx context.Context, tx *sql.Tx, userID string, event SpaceEvent, cache map[string]bool) (bool, error) {
	key := event.SpaceID + "\x00artifact\x00" + event.EntityID
	if visible, ok := cache[key]; ok {
		return visible, nil
	}
	visible, err := seesTx(ctx, tx, "page", event.EntityID, userID)
	if err != nil {
		return false, err
	}
	cache[key] = visible
	return visible, nil
}

func conversationEventVisibleTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string, cache map[string]bool) (bool, error) {
	key := spaceID + "\x00conversation\x00" + conversationID
	if visible, ok := cache[key]; ok {
		return visible, nil
	}
	visible, err := conversationReadableTx(ctx, tx, userID, spaceID, conversationID)
	if err != nil {
		return false, err
	}
	cache[key] = visible
	return visible, nil
}

func conversationReadableTx(ctx context.Context, tx *sql.Tx, userID, spaceID, conversationID string) (bool, error) {
	permissions, _, err := channelPermissionsTx(ctx, tx, userID, spaceID, conversationID)
	switch {
	case errors.Is(err, ErrSpaceForbidden), errors.Is(err, ErrSpaceNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return permissions.Has(PermissionMessagesRead), nil
}

func sharedWorkspaceEventVisibleTx(ctx context.Context, tx *sql.Tx, userID string, event SpaceEvent, cache map[string]bool) (bool, error) {
	workspaceID := ""
	if len(event.Payload) > 0 {
		var payload struct {
			WorkspaceID string `json:"workspace_id"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return false, err
		}
		workspaceID = strings.TrimSpace(payload.WorkspaceID)
	}
	if workspaceID == "" {
		workspaceID = strings.TrimSpace(event.EntityID)
	}
	if workspaceID == "" || tx == nil {
		return false, nil
	}
	key := event.SpaceID + "\x00shared_workspace\x00" + workspaceID
	if visible, ok := cache[key]; ok {
		return visible, nil
	}
	visible, err := seesTx(ctx, tx, "workspace", workspaceID, userID)
	if err != nil {
		return false, err
	}
	cache[key] = visible
	return visible, nil
}

var spaceWideEventFamilies = []string{"space.", "member.", "owner.", "role.", "roles.", "team.", "task.", "task_comment.", "task_label.", "space_team_env.", "emoji.", "sticker."}

func spaceWideEvent(eventType string) bool {
	if eventType == PermissionsEvent {
		return true
	}
	for _, family := range spaceWideEventFamilies {
		if strings.HasPrefix(eventType, family) {
			return true
		}
	}
	return false
}

// personalTaskEvent holds for news that only one person hears, which names them.
func personalTaskEvent(event SpaceEvent, userID string) (bool, error) {
	var payload struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return false, err
	}
	return payload.UserID != "" && payload.UserID == userID, nil
}

// taskPlaceEventVisibleTx holds for a project, view or link that someone may see. Anyone may hear that one is gone,
// since the event says nothing but its ID.
func taskPlaceEventVisibleTx(ctx context.Context, tx *sql.Tx, userID string, event SpaceEvent, cache map[string]bool) (bool, error) {
	var payload struct {
		TeamID      string `json:"team_id"`
		ProjectID   string `json:"project_id"`
		OwnerUserID string `json:"owner_user_id"`
		Shared      *bool  `json:"shared"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return false, err
	}
	if payload.Shared != nil && !*payload.Shared && payload.OwnerUserID != userID {
		return false, nil
	}
	if strings.HasSuffix(event.EventType, ".removed") {
		return true, nil
	}
	if payload.TeamID != "" {
		return taskEventVisibleTx(ctx, tx, userID, event, cache)
	}
	if payload.ProjectID == "" {
		return true, nil
	}
	key := event.SpaceID + "\x00project\x00" + payload.ProjectID
	if visible, ok := cache[key]; ok {
		return visible, nil
	}
	visible, err := seesTx(ctx, tx, "project", payload.ProjectID, userID)
	if err != nil {
		return false, err
	}
	cache[key] = visible
	return visible, nil
}
