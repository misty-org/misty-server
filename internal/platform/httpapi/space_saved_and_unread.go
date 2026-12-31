package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (s *SpacesService) MarkUnreadFromMessage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.MarkUnreadFromMessage(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) SavedMessages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			items, err := s.database.ListSavedMessages(r.Context(), userID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"saved_messages": items})
			return
		}
		var body struct {
			SpaceID   string `json:"space_id"`
			MessageID string `json:"message_id"`
			Note      string `json:"note"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, err := s.database.SaveMessageForLater(r.Context(), userID, body.SpaceID, body.MessageID, body.Note)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}

func (s *SpacesService) UnsaveMessage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.UnsaveMessage(r.Context(), userID, chi.URLParam(r, "messageID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) UnreadChannels() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		items, err := s.database.UnreadChannelsCatchUp(r.Context(), userID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"unread_channels": items})
	}
}
