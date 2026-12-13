package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) ConversationRepository() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			URL           string `json:"url"`
			DefaultBranch string `json:"default_branch"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, err := s.database.SetSpaceChannelRepository(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"),
			db.ChannelRepository{URL: body.URL, DefaultBranch: body.DefaultBranch})
		if errors.Is(err, db.ErrChannelRepositoryInUse) {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "repository_in_use"})
			return
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}
