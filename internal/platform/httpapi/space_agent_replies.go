package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxAgentReplyBodyBytes = 256 << 10

func (s *SpacesService) AgentReplies() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		var body db.AgentReplyInput
		if decodeJSONUpTo(w, r, &body, maxAgentReplyBodyBytes) != nil {
			return
		}
		message, err := s.database.CreateAgentReply(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"), body)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": message})
	}
}
