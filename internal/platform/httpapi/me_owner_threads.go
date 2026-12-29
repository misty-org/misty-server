package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func ListOwnerWorkspaceThreads(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		workspaceID := strings.TrimSpace(chi.URLParam(r, "workspaceID"))
		includeArchived := r.URL.Query().Get("include_archived") == "1" || r.URL.Query().Get("include_archived") == "true"
		items, err := database.ListOwnerWorkspaceThreads(r.Context(), userID, workspaceID, includeArchived)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"threads": items})
	}
}

func PutOwnerWorkspaceThread(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		workspaceID := strings.TrimSpace(chi.URLParam(r, "workspaceID"))
		var body struct {
			ID               string        `json:"id"`
			Name             string        `json:"name"`
			GitBranch        *string       `json:"git_branch"`
			WorktreePath     *string       `json:"worktree_path"`
			IsDefault        *bool         `json:"is_default"`
			Archived         *bool         `json:"archived"`
			StartedBy        *db.StartedBy `json:"started_by"`
			ExpectedRevision int64         `json:"expected_revision"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		thread, err := database.UpsertOwnerWorkspaceThread(r.Context(), userID, workspaceID, db.PutOwnerWorkspaceThreadInput{
			ID:               body.ID,
			Name:             body.Name,
			GitBranch:        body.GitBranch,
			WorktreePath:     body.WorktreePath,
			IsDefault:        body.IsDefault,
			Archived:         body.Archived,
			ExpectedRevision: body.ExpectedRevision,
			StartedBy:        body.StartedBy,
		})
		if err != nil {
			writeOwnerSyncError(w, err, thread)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, thread.ServerID)
		writeJSON(w, http.StatusOK, thread)
	}
}

func DeleteOwnerWorkspaceThread(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		workspaceID := strings.TrimSpace(chi.URLParam(r, "workspaceID"))
		threadID := strings.TrimSpace(chi.URLParam(r, "threadID"))
		if err := database.DeleteOwnerWorkspaceThread(r.Context(), userID, workspaceID, threadID); err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func DeleteOwnerAgentSession(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		sessionID := strings.TrimSpace(chi.URLParam(r, "sessionID"))
		if err := database.DeleteOwnerAgentSession(r.Context(), userID, sessionID); err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
