package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func ListOwnerBuildThreads(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		threads, err := database.ListOwnerBuildThreads(r.Context(), userID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
	}
}

func PutOwnerBuildThread(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ThreadID       string  `json:"thread_id"`
			HostDeviceID   string  `json:"host_device_id"`
			HostDeviceName string  `json:"host_device_name"`
			FolderID       string  `json:"folder_id"`
			FolderName     string  `json:"folder_name"`
			FolderPath     string  `json:"folder_path"`
			CheckoutPath   string  `json:"checkout_path"`
			WorktreeMode   string  `json:"worktree_mode"`
			WorktreeBranch string  `json:"worktree_branch"`
			Title          string  `json:"title"`
			Engine         string  `json:"engine"`
			Note           *string `json:"note"`
			Archived       bool    `json:"archived"`
			UpdatedAt      *string `json:"updated_at"`
		}
		if decodeJSONUpTo(w, r, &body, maxJSONBodyBytes) != nil {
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

		hostDeviceID := strings.TrimSpace(body.HostDeviceID)
		if hostDeviceID == "" {
			hostDeviceID = strings.TrimSpace(r.Header.Get("X-Misty-Device"))
		}

		thread, err := database.UpsertOwnerBuildThread(r.Context(), userID, db.UpsertOwnerBuildThreadInput{
			ThreadID:       body.ThreadID,
			HostDeviceID:   hostDeviceID,
			HostDeviceName: body.HostDeviceName,
			FolderID:       body.FolderID,
			FolderName:     body.FolderName,
			FolderPath:     body.FolderPath,
			CheckoutPath:   body.CheckoutPath,
			WorktreeMode:   body.WorktreeMode,
			WorktreeBranch: body.WorktreeBranch,
			Title:          body.Title,
			Engine:         body.Engine,
			Note:           body.Note,
			Archived:       body.Archived,
			UpdatedAt:      parsedUpdatedAt,
		})
		if errors.Is(err, db.ErrOwnerBuildThreadInvalid) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, thread)
	}
}

func DeleteOwnerBuildThread(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		threadID := strings.TrimSpace(chi.URLParam(r, "threadID"))
		if threadID == "" {
			threadID = strings.TrimSpace(r.URL.Query().Get("thread_id"))
		}
		if threadID == "" {
			threadID = strings.TrimSpace(r.URL.Query().Get("id"))
		}
		if err := database.DeleteOwnerBuildThread(r.Context(), userID, threadID); err != nil {
			if errors.Is(err, db.ErrOwnerBuildThreadInvalid) {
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
