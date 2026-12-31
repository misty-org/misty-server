package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (s *SpacesService) ChannelLinks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			conversationID := r.URL.Query().Get("conversation_id")
			links, err := s.database.SpaceChannelLinks(r.Context(), userID, spaceID, conversationID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"links": links})
		case http.MethodPost:
			var body struct {
				ConversationID string `json:"conversation_id"`
				Kind           string `json:"kind"`
				Label          string `json:"label"`
				URL            string `json:"url"`
				TargetID       string `json:"target_id"`
			}
			if decodeJSON(w, r, &body) != nil {
				return
			}
			link, err := s.database.CreateSpaceChannelLink(r.Context(), userID, spaceID, body.ConversationID, body.Kind, body.Label, body.URL, body.TargetID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"link": link})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) ReorderChannelLinks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			ConversationID string   `json:"conversation_id"`
			IDs            []string `json:"ids"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if err := s.database.ReorderSpaceChannelLinks(r.Context(), userID, chi.URLParam(r, "spaceID"), body.ConversationID, body.IDs); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) DeleteChannelLink() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.DeleteSpaceChannelLink(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "linkID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
