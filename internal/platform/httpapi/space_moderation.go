package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) Bans() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		bans, err := s.database.SpaceBans(r.Context(), userID, chi.URLParam(r, "spaceID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"bans": bans})
	}
}

func (s *SpacesService) BanMember() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			UserID             string `json:"user_id"`
			Reason             string `json:"reason"`
			DeleteMessageHours int    `json:"delete_message_hours"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		ban, deletedCount, err := s.database.BanSpaceMember(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			strings.TrimSpace(body.UserID),
			body.Reason,
			body.DeleteMessageHours,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ban":              ban,
			"deleted_messages": deletedCount,
		})
	}
}

func (s *SpacesService) UnbanMember() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		err := s.database.UnbanSpaceMember(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "userID"),
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) SetMemberTimeout() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			DurationSeconds int    `json:"duration_seconds"`
			Reason          string `json:"reason"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		until, err := s.database.SetSpaceMemberTimeout(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "userID"),
			body.DurationSeconds,
			body.Reason,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"user_id":         chi.URLParam(r, "userID"),
			"timed_out_until": until,
		})
	}
}

func (s *SpacesService) BulkDeleteMessages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			ConversationID string   `json:"conversation_id"`
			MessageIDs     []string `json:"message_ids"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		deleted, err := s.database.BulkDeleteSpaceMessages(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			strings.TrimSpace(body.ConversationID),
			body.MessageIDs,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"deleted_ids": deleted,
			"count":       len(deleted),
		})
	}
}

var _ = db.ErrSpaceBanned
