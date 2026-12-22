package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func ListOwnerBots(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListOwnerBots(r.Context(), userID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"bots": items})
	}
}

func PutOwnerBot(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID               string `json:"id"`
			HomeDeviceID     string `json:"home_device_id"`
			Name             string `json:"name"`
			Avatar           string `json:"avatar"`
			ThreadID         string `json:"thread_id"`
			ExpectedRevision int64  `json:"expected_revision"`
			Archived         *bool  `json:"archived"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		bot, err := database.UpsertOwnerBot(r.Context(), userID, db.PutOwnerBotInput{
			ID:               body.ID,
			HomeDeviceID:     body.HomeDeviceID,
			Name:             body.Name,
			Avatar:           body.Avatar,
			ThreadID:         body.ThreadID,
			ExpectedRevision: body.ExpectedRevision,
			Archived:         body.Archived,
		})
		if err != nil {
			writeOwnerSyncError(w, err, bot)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, bot.ServerID)
		writeJSON(w, http.StatusOK, bot)
	}
}

func ListOwnerBotDelegations(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		items, err := database.ListOwnerBotDelegations(r.Context(), userID, botID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"delegations": items})
	}
}

func PutOwnerBotDelegation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		var body struct {
			ID               string          `json:"id"`
			ParentRequestID  string          `json:"parent_request_id"`
			ChildRequestID   string          `json:"child_request_id"`
			ChildDeviceID    string          `json:"child_device_id"`
			ChildWorkspaceID string          `json:"child_workspace_id"`
			ChildSessionID   string          `json:"child_session_id"`
			ChildRunID       string          `json:"child_run_id"`
			PayloadBlobID    string          `json:"payload_blob_id"`
			Status           string          `json:"status"`
			ResultBlobID     string          `json:"result_blob_id"`
			ErrorCode        string          `json:"error_code"`
			PendingApprovals json.RawMessage `json:"pending_approvals"`
			ExpectedRevision int64           `json:"expected_revision"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		deleg, err := database.UpsertOwnerBotDelegation(r.Context(), userID, botID, db.PutOwnerBotDelegationInput{
			ID:                   body.ID,
			ParentRequestID:      body.ParentRequestID,
			ChildRequestID:       body.ChildRequestID,
			ChildDeviceID:        body.ChildDeviceID,
			ChildWorkspaceID:     body.ChildWorkspaceID,
			ChildSessionID:       body.ChildSessionID,
			ChildRunID:           body.ChildRunID,
			PayloadBlobID:        body.PayloadBlobID,
			Status:               body.Status,
			ResultBlobID:         body.ResultBlobID,
			ErrorCode:            body.ErrorCode,
			PendingApprovalsJSON: body.PendingApprovals,
			ExpectedRevision:     body.ExpectedRevision,
		})
		if err != nil {
			writeOwnerSyncError(w, err, deleg)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, deleg)
	}
}
