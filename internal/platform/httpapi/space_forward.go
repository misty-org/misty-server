package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (s *SpacesService) ForwardMessage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			TargetConversationID string `json:"target_conversation_id"`
			Note                 string `json:"note"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		msg, err := s.database.ForwardSpaceMessage(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), body.TargetConversationID, body.Note)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		tellChat(r.Context(), s.database, msg)
		writeJSON(w, http.StatusCreated, map[string]any{"message": msg})
	}
}

func (s *SpacesService) MessageReference() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		ref, err := s.database.MessageReferencePreview(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ref)
	}
}

func (s *SpacesService) MessageReactionUsers() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		users, err := s.database.MessageReactionUsers(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), chi.URLParam(r, "emoji"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"users": users})
	}
}
