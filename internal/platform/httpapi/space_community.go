package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (s *SpacesService) SpaceEvents() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			events, err := s.database.ListSpaceCalendarEvents(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"events": events})
		case http.MethodPost:
			var body struct {
				ConversationID string `json:"conversation_id"`
				Title          string `json:"title"`
				Description    string `json:"description"`
				Location       string `json:"location"`
				StartsAt       string `json:"starts_at"`
				EndsAt         string `json:"ends_at"`
			}
			if decodeJSONUpTo(w, r, &body, 32<<10) != nil {
				return
			}
			startsAt, err := time.Parse(time.RFC3339, strings.TrimSpace(body.StartsAt))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "message": "Invalid start time."})
				return
			}
			var endsAt *time.Time
			if raw := strings.TrimSpace(body.EndsAt); raw != "" {
				parsed, err := time.Parse(time.RFC3339, raw)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "message": "Invalid end time."})
					return
				}
				endsAt = &parsed
			}
			msg, err := s.database.CreateSpaceCalendarEvent(
				r.Context(),
				userID,
				spaceID,
				strings.TrimSpace(body.ConversationID),
				body.Title,
				body.Description,
				body.Location,
				startsAt,
				endsAt,
			)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"message": msg})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) SpaceEventRSVP() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Status string `json:"status"`
		}
		if decodeJSONUpTo(w, r, &body, 4<<10) != nil {
			return
		}
		ev, err := s.database.SetSpaceCalendarEventRSVP(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "eventID"),
			body.Status,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"event": ev})
	}
}

func (s *SpacesService) DeleteSpaceEvent() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.DeleteSpaceCalendarEvent(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "eventID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) SpaceAnalytics() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		analytics, err := s.database.GetSpaceAnalytics(r.Context(), userID, chi.URLParam(r, "spaceID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, analytics)
	}
}
