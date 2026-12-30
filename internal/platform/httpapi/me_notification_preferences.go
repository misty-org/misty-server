package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const maxNotificationPrefsBytes = 16 << 10

// GetOwnerNotificationPreferences serves GET /v1/me/notification-preferences.
func GetOwnerNotificationPreferences(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		prefs, err := database.ListOwnerNotificationPreferences(r.Context(), userID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, prefs)
	}
}

// PutOwnerNotificationPreference serves PUT /v1/me/notification-preferences.
func PutOwnerNotificationPreference(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			HostDeviceID string                    `json:"host_device_id"`
			Severities   db.NotificationSeverities `json:"severities"`
		}
		if decodeJSONUpTo(w, r, &body, maxNotificationPrefsBytes) != nil {
			return
		}
		saved, err := database.UpsertOwnerNotificationPreference(
			r.Context(),
			userID,
			body.HostDeviceID,
			body.Severities,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	}
}

// DeleteOwnerNotificationPreference serves DELETE /v1/me/notification-preferences?host_device_id=...
func DeleteOwnerNotificationPreference(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		hostDeviceID := strings.TrimSpace(r.URL.Query().Get("host_device_id"))
		if err := database.DeleteOwnerNotificationPreference(r.Context(), userID, hostDeviceID); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// WaitingAlert serves POST /v1/spaces/{spaceID}/shared-workspaces/{workspaceID}/waiting-alert.
func (s *SharedWorkspaces) WaitingAlert() http.HandlerFunc {
	return s.route(func(c sharedCall) {
		var body struct {
			TurnID        string   `json:"turn_id"`
			ChatID        string   `json:"chat_id"`
			TargetUserIDs []string `json:"target_user_ids"`
			Reason        string   `json:"reason"`
		}
		if !c.decode(&body, maxNotificationPrefsBytes) {
			return
		}
		notice, err := push.New(push.SharedWaiting, push.Fields{
			Space:   c.spaceID,
			Channel: c.id,
			Thread:  strings.TrimSpace(body.ChatID),
		})
		if err != nil {
			writeJSON(c.w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "Invalid waiting alert target."})
			return
		}
		err = s.database.NotifySharedWorkspaceWaiting(
			context.WithoutCancel(c.r.Context()),
			c.userID,
			c.spaceID,
			c.id,
			db.SharedWaitingAlertInput{
				TurnID:        body.TurnID,
				ChatID:        body.ChatID,
				TargetUserIDs: body.TargetUserIDs,
				Reason:        body.Reason,
			},
			notice,
		)
		c.answer(http.StatusNoContent, nil, err)
	})
}
