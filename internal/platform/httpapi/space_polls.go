package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (s *SpacesService) CreatePoll() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			ConversationID string   `json:"conversation_id"`
			ThreadRootID   string   `json:"thread_root_id"`
			Question       string   `json:"question"`
			Options        []string `json:"options"`
			AllowMultiple  bool     `json:"allow_multiple"`
			EndsAt         string   `json:"ends_at"`
		}
		if decodeJSONUpTo(w, r, &body, 32<<10) != nil {
			return
		}
		var endsAt *time.Time
		if raw := strings.TrimSpace(body.EndsAt); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "message": "Invalid poll end time."})
				return
			}
			endsAt = &parsed
		}
		msg, err := s.database.CreateSpacePoll(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			strings.TrimSpace(body.ConversationID),
			strings.TrimSpace(body.ThreadRootID),
			body.Question,
			body.Options,
			body.AllowMultiple,
			endsAt,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": msg})
	}
}

func (s *SpacesService) VotePoll() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			OptionIDs []string `json:"option_ids"`
		}
		if decodeJSONUpTo(w, r, &body, 8<<10) != nil {
			return
		}
		poll, err := s.database.VoteSpacePoll(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "pollID"), body.OptionIDs)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"poll": poll})
	}
}

func (s *SpacesService) ClosePoll() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		poll, err := s.database.CloseSpacePoll(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "pollID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"poll": poll})
	}
}

func (s *SpacesService) DeletePoll() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.DeleteSpacePoll(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "pollID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
