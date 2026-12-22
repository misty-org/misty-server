package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const spaceMemoryPublicationBodyLimit = 256 << 10

func writeSpaceMemoryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrMemoryInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
	case errors.Is(err, db.ErrMemoryNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrMemoryConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "conflict"})
	default:
		writeSpaceError(w, err)
	}
}

func (s *SpacesService) SpaceMemoryPublications() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		if spaceID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}

		switch r.Method {
		case http.MethodGet:
			q := r.URL.Query()
			limit := 0
			if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
				parsed, err := strconv.Atoi(raw)
				if err != nil || parsed < 1 {
					writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
					return
				}
				limit = parsed
			}
			items, err := s.database.ListSpaceMemoryPublications(r.Context(), userID, spaceID, db.ListSpaceMemoryPublicationsFilter{
				Query:             strings.TrimSpace(q.Get("q")),
				IncludeWithdrawn:  q.Get("include_withdrawn") == "1" || q.Get("include_withdrawn") == "true",
				IncludeSuperseded: q.Get("include_superseded") == "1" || q.Get("include_superseded") == "true",
				IncludeExpired:    q.Get("include_expired") == "1" || q.Get("include_expired") == "true",
				Limit:             limit,
			})
			if err != nil {
				writeSpaceMemoryError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"publications": items})

		case http.MethodPost:
			var body struct {
				ID        string  `json:"id"`
				Title     string  `json:"title"`
				Body      string  `json:"body"`
				SourceRef string  `json:"source_ref"`
				ExpiresAt *string `json:"expires_at"`
			}
			if decodeJSONUpTo(w, r, &body, spaceMemoryPublicationBodyLimit) != nil {
				return
			}
			expiresAt, valid := parseOptionalRFC3339(body.ExpiresAt)
			if !valid {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
				return
			}
			pub, err := s.database.PublishSpaceMemory(r.Context(), userID, db.CreateSpaceMemoryPublicationInput{
				ID:        body.ID,
				SpaceID:   spaceID,
				Title:     body.Title,
				Body:      body.Body,
				SourceRef: body.SourceRef,
				ExpiresAt: expiresAt,
			})
			if err != nil {
				writeSpaceMemoryError(w, err)
				return
			}
			setServerIDHeader(w, pub.ServerID)
			writeJSON(w, http.StatusCreated, pub)

		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) SpaceMemoryPublication() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		pubID := strings.TrimSpace(chi.URLParam(r, "pubID"))
		if spaceID == "" || pubID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}

		switch r.Method {
		case http.MethodPatch:
			var body struct {
				Title            *string `json:"title"`
				Body             *string `json:"body"`
				SourceRef        *string `json:"source_ref"`
				ExpiresAt        *string `json:"expires_at"`
				ClearExpiresAt   bool    `json:"clear_expires_at"`
				Supersede        bool    `json:"supersede"`
				ExpectedRevision int64   `json:"expected_revision"`
			}
			if decodeJSONUpTo(w, r, &body, spaceMemoryPublicationBodyLimit) != nil {
				return
			}
			expiresAt, valid := parseOptionalRFC3339(body.ExpiresAt)
			if !valid {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
				return
			}
			pub, err := s.database.UpdateSpaceMemoryPublication(r.Context(), userID, spaceID, pubID, db.UpdateSpaceMemoryPublicationInput{
				Title:            body.Title,
				Body:             body.Body,
				SourceRef:        body.SourceRef,
				ExpiresAt:        expiresAt,
				ClearExpiresAt:   body.ClearExpiresAt,
				Supersede:        body.Supersede,
				ExpectedRevision: body.ExpectedRevision,
			})
			if err != nil {
				writeSpaceMemoryError(w, err)
				return
			}
			setServerIDHeader(w, pub.ServerID)
			writeJSON(w, http.StatusOK, pub)

		case http.MethodDelete:
			pub, err := s.database.WithdrawSpaceMemoryPublication(r.Context(), userID, spaceID, pubID)
			if err != nil {
				writeSpaceMemoryError(w, err)
				return
			}
			setServerIDHeader(w, pub.ServerID)
			writeJSON(w, http.StatusOK, pub)

		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}
