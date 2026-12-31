package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) SidebarPrefs() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			prefs, err := s.database.UserSpaceSidebarPrefs(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, prefs)
		case http.MethodPut:
			var body db.UserSpaceSidebarPrefs
			if decodeJSON(w, r, &body) != nil {
				return
			}
			saved, err := s.database.SaveUserSpaceSidebarPrefs(r.Context(), userID, spaceID, body)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, saved)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) MarkSpaceReadAll() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		var body struct {
			CategoryID      string   `json:"category_id"`
			ConversationIDs []string `json:"conversation_ids"`
			IncludeGeneral  *bool    `json:"include_general"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		includeGeneral := body.CategoryID == "" && len(body.ConversationIDs) == 0
		if body.IncludeGeneral != nil {
			includeGeneral = *body.IncludeGeneral
		}
		marked, err := s.database.MarkSpaceChannelsRead(r.Context(), userID, spaceID, body.CategoryID, body.ConversationIDs, includeGeneral)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		for _, convID := range marked {
			clearChat(r, s.database, userID, spaceID, convID)
		}
		writeJSON(w, http.StatusOK, map[string]any{"marked": marked})
	}
}
