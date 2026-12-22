package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxMemoryRequestBytes = 512 << 10

func writeMemoryError(w http.ResponseWriter, err error, current any) {
	switch {
	case errors.Is(err, db.ErrMemoryInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
	case errors.Is(err, db.ErrMemoryNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrMemoryConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "revision_conflict", "current": current})
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func parseOptionalRFC3339(raw *string) (*time.Time, bool) {
	if raw == nil {
		return nil, true
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, true
	}
	parsed, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return nil, false
	}
	utc := parsed.UTC()
	return &utc, true
}

func ListOwnerMemory(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		items, err := database.ListOwnerMemoryItems(r.Context(), userID, db.ListOwnerMemoryFilter{
			SourceRef:         strings.TrimSpace(q.Get("source_ref")),
			IncludeDeleted:    q.Get("include_deleted") == "1" || q.Get("include_deleted") == "true",
			IncludeSuperseded: q.Get("include_superseded") == "1" || q.Get("include_superseded") == "true",
			IncludeExpired:    q.Get("include_expired") == "1" || q.Get("include_expired") == "true",
		})
		if err != nil {
			writeMemoryError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func CreateOwnerMemory(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID        string  `json:"id"`
			Title     string  `json:"title"`
			Body      string  `json:"body"`
			SourceRef string  `json:"source_ref"`
			ExpiresAt *string `json:"expires_at"`
		}
		if decodeJSONUpTo(w, r, &body, maxMemoryRequestBytes) != nil {
			return
		}
		expiresAt, valid := parseOptionalRFC3339(body.ExpiresAt)
		if !valid {
			writeMemoryError(w, db.ErrMemoryInvalid, nil)
			return
		}
		item, created, err := database.CreateOwnerMemoryItem(r.Context(), userID, db.CreateOwnerMemoryItemInput{
			ID:        body.ID,
			Title:     body.Title,
			Body:      body.Body,
			SourceRef: body.SourceRef,
			ExpiresAt: expiresAt,
		})
		if err != nil {
			writeMemoryError(w, err, item)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, item.ServerID)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, item)
	}
}

func UpdateOwnerMemory(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		memoryID := strings.TrimSpace(chi.URLParam(r, "memoryID"))
		var body struct {
			Title            *string `json:"title"`
			Body             *string `json:"body"`
			SupersededBy     *string `json:"superseded_by"`
			ExpiresAt        *string `json:"expires_at"`
			ClearExpiresAt   bool    `json:"clear_expires_at"`
			ExpectedRevision int64   `json:"expected_revision"`
		}
		if decodeJSONUpTo(w, r, &body, maxMemoryRequestBytes) != nil {
			return
		}
		expiresAt, valid := parseOptionalRFC3339(body.ExpiresAt)
		if !valid {
			writeMemoryError(w, db.ErrMemoryInvalid, nil)
			return
		}
		item, err := database.UpdateOwnerMemoryItem(r.Context(), userID, memoryID, db.UpdateOwnerMemoryItemInput{
			Title:            body.Title,
			Body:             body.Body,
			SupersededBy:     body.SupersededBy,
			ExpiresAt:        expiresAt,
			ClearExpiresAt:   body.ClearExpiresAt,
			ExpectedRevision: body.ExpectedRevision,
		})
		if err != nil {
			writeMemoryError(w, err, item)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, item.ServerID)
		writeJSON(w, http.StatusOK, item)
	}
}

func DeleteOwnerMemory(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		memoryID := strings.TrimSpace(chi.URLParam(r, "memoryID"))
		item, err := database.DeleteOwnerMemoryItem(r.Context(), userID, memoryID)
		if err != nil {
			writeMemoryError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, item.ServerID)
		writeJSON(w, http.StatusOK, item)
	}
}
