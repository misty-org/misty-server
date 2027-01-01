package api

import (
	"errors"
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeOwnerSyncError(w http.ResponseWriter, err error, current any) {
	switch {
	case errors.Is(err, db.ErrOwnerSyncInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
	case errors.Is(err, db.ErrOwnerSyncForbidden), errors.Is(err, db.ErrSpaceForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
	case errors.Is(err, db.ErrOwnerSyncNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrOwnerSyncFull):
		writeJSON(w, http.StatusInsufficientStorage, map[string]string{"code": "conversations_full"})
	case errors.Is(err, db.ErrOwnerSyncConflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"code":    "conflict",
			"error":   "conflict",
			"current": current,
		})
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func ListOwnerAgentSessions(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListOwnerAgentSessions(r.Context(), userID, r.URL.Query().Get("workspace_id"), r.URL.Query().Get("thread_id"))
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"sessions": items})
	}
}

func PutOwnerAgentSession(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID               string        `json:"id"`
			WorkspaceID      string        `json:"workspace_id"`
			ThreadID         *string       `json:"thread_id"`
			DeviceID         string        `json:"device_id"`
			EngineID         string        `json:"engine_id"`
			Title            string        `json:"title"`
			Status           string        `json:"status"`
			ActiveRunID      *string       `json:"active_run_id"`
			Archived         *bool         `json:"archived"`
			StartedBy        *db.StartedBy `json:"started_by"`
			ExpectedRevision int64         `json:"expected_revision"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		sess, err := database.UpsertOwnerAgentSession(r.Context(), userID, db.PutOwnerAgentSessionInput{
			ID:               body.ID,
			WorkspaceID:      body.WorkspaceID,
			ThreadID:         body.ThreadID,
			DeviceID:         body.DeviceID,
			EngineID:         body.EngineID,
			Title:            body.Title,
			Status:           body.Status,
			ActiveRunID:      body.ActiveRunID,
			StartedBy:        body.StartedBy,
			Archived:         body.Archived,
			ExpectedRevision: body.ExpectedRevision,
		})
		if err != nil {
			writeOwnerSyncError(w, err, sess)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, sess.ServerID)
		writeJSON(w, http.StatusOK, sess)
	}
}
