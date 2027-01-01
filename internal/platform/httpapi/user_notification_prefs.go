package api

import (
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) NotificationPrefs() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			prefs, err := s.database.GetUserNotificationPrefs(r.Context(), userID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, prefs)
			return
		}
		var body db.UserNotificationPrefs
		if decodeJSON(w, r, &body) != nil {
			return
		}
		var saved db.UserNotificationPrefs
		var err error
		if fields := fieldsAsked(r); len(fields) > 0 {
			saved, err = s.database.SaveUserNotificationFields(r.Context(), userID, body, fields)
		} else {
			saved, err = s.database.SaveUserNotificationPrefs(r.Context(), userID, body)
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	}
}
