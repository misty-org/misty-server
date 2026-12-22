package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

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
		deviceID, ok := vaultRequestDeviceID(w, r, database, userID)
		if !ok {
			return
		}
		q := r.URL.Query()
		items, err := database.ListOwnerMemoryItems(r.Context(), userID, deviceID, db.ListOwnerMemoryFilter{
			SourceRef:         strings.TrimSpace(q.Get("source_ref")),
			IncludeDeleted:    q.Get("include_deleted") == "1" || q.Get("include_deleted") == "true",
			IncludeSuperseded: q.Get("include_superseded") == "1" || q.Get("include_superseded") == "true",
			IncludeExpired:    q.Get("include_expired") == "1" || q.Get("include_expired") == "true",
		})
		if err != nil {
			writeVaultError(w, err, nil)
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
		deviceID, ok := vaultRequestDeviceID(w, r, database, userID)
		if !ok {
			return
		}
		var body struct {
			ID        string  `json:"id"`
			BlobID    string  `json:"blob_id"`
			SourceRef string  `json:"source_ref"`
			ExpiresAt *string `json:"expires_at"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		expiresAt, valid := parseOptionalRFC3339(body.ExpiresAt)
		if !valid {
			writeVaultError(w, db.ErrVaultInvalid, nil)
			return
		}
		item, created, err := database.CreateOwnerMemoryItem(r.Context(), userID, deviceID, db.CreateOwnerMemoryItemInput{
			ID:        body.ID,
			BlobID:    body.BlobID,
			SourceRef: body.SourceRef,
			ExpiresAt: expiresAt,
		})
		if err != nil {
			writeVaultError(w, err, item)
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
		deviceID, ok := vaultRequestDeviceID(w, r, database, userID)
		if !ok {
			return
		}
		memoryID := strings.TrimSpace(chi.URLParam(r, "memoryID"))
		var body struct {
			BlobID           *string `json:"blob_id"`
			SupersededBy     *string `json:"superseded_by"`
			ExpiresAt        *string `json:"expires_at"`
			ClearExpiresAt   bool    `json:"clear_expires_at"`
			ExpectedRevision int64   `json:"expected_revision"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		expiresAt, valid := parseOptionalRFC3339(body.ExpiresAt)
		if !valid {
			writeVaultError(w, db.ErrVaultInvalid, nil)
			return
		}
		item, err := database.UpdateOwnerMemoryItem(r.Context(), userID, deviceID, memoryID, db.UpdateOwnerMemoryItemInput{
			BlobID:           body.BlobID,
			SupersededBy:     body.SupersededBy,
			ExpiresAt:        expiresAt,
			ClearExpiresAt:   body.ClearExpiresAt,
			ExpectedRevision: body.ExpectedRevision,
		})
		if err != nil {
			writeVaultError(w, err, item)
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
		deviceID, ok := vaultRequestDeviceID(w, r, database, userID)
		if !ok {
			return
		}
		memoryID := strings.TrimSpace(chi.URLParam(r, "memoryID"))
		item, err := database.DeleteOwnerMemoryItem(r.Context(), userID, deviceID, memoryID)
		if err != nil {
			writeVaultError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, item.ServerID)
		writeJSON(w, http.StatusOK, item)
	}
}
