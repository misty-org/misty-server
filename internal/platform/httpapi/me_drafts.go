package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func ListOwnerDrafts(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		drafts, err := database.ListOwnerDrafts(r.Context(), userID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"drafts": drafts})
	}
}

func PutOwnerDraft(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			DraftKey    string  `json:"draft_key"`
			TargetKind  string  `json:"target_kind"`
			TargetID    string  `json:"target_id"`
			Title       string  `json:"title"`
			FolderLabel string  `json:"folder_label"`
			Body        string  `json:"body"`
			UpdatedAt   *string `json:"updated_at"`
			DeviceID    string  `json:"device_id"`
		}
		if decodeJSONUpTo(w, r, &body, db.MaxOwnerDraftBodyBytes+maxJSONBodyBytes) != nil {
			return
		}

		var parsedUpdatedAt *time.Time
		if body.UpdatedAt != nil && strings.TrimSpace(*body.UpdatedAt) != "" {
			ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*body.UpdatedAt))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
				return
			}
			parsedUpdatedAt = &ts
		}

		deviceID := strings.TrimSpace(body.DeviceID)
		if deviceID == "" {
			deviceID = strings.TrimSpace(r.Header.Get("X-Misty-Device"))
		}

		draft, err := database.UpsertOwnerDraft(r.Context(), userID, db.UpsertOwnerDraftInput{
			DraftKey:    body.DraftKey,
			TargetKind:  body.TargetKind,
			TargetID:    body.TargetID,
			Title:       body.Title,
			FolderLabel: body.FolderLabel,
			Body:        body.Body,
			UpdatedAt:   parsedUpdatedAt,
			DeviceID:    deviceID,
		})
		if errors.Is(err, db.ErrOwnerDraftInvalid) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, draft)
	}
}

func DeleteOwnerDraft(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		key := r.URL.Query().Get("key")
		if err := database.DeleteOwnerDraft(r.Context(), userID, key); err != nil {
			if errors.Is(err, db.ErrOwnerDraftInvalid) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
				return
			}
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}
