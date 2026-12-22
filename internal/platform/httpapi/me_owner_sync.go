package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeOwnerSyncError(w http.ResponseWriter, err error, current any) {
	switch {
	case errors.Is(err, db.ErrOwnerSyncInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
	case errors.Is(err, db.ErrOwnerSyncForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
	case errors.Is(err, db.ErrOwnerSyncNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrOwnerSyncConflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "conflict",
			"current": current,
		})
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func ListOwnerWorkspaces(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListOwnerWorkspaces(r.Context(), userID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"workspaces": items})
	}
}

func PutOwnerWorkspace(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID               string          `json:"id"`
			DeviceID         string          `json:"device_id"`
			Name             string          `json:"name"`
			MetadataJSON     json.RawMessage `json:"metadata_json"`
			ExpectedRevision int64           `json:"expected_revision"`
			Archived         *bool           `json:"archived"`
		}
		if decodeJSONUpTo(w, r, &body, 128<<10) != nil {
			return
		}
		ws, err := database.UpsertOwnerWorkspace(r.Context(), userID, db.PutOwnerWorkspaceInput{
			ID:               body.ID,
			DeviceID:         body.DeviceID,
			Name:             body.Name,
			MetadataJSON:     body.MetadataJSON,
			ExpectedRevision: body.ExpectedRevision,
			Archived:         body.Archived,
		})
		if err != nil {
			writeOwnerSyncError(w, err, ws)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, ws.ServerID)
		writeJSON(w, http.StatusOK, ws)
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
			ID               string  `json:"id"`
			WorkspaceID      string  `json:"workspace_id"`
			ThreadID         *string `json:"thread_id"`
			DeviceID         string  `json:"device_id"`
			EngineID         string  `json:"engine_id"`
			Title            string  `json:"title"`
			Status           string  `json:"status"`
			ActiveRunID      *string `json:"active_run_id"`
			Archived         *bool   `json:"archived"`
			ExpectedRevision int64   `json:"expected_revision"`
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

func CreateOwnerRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID          string `json:"id"`
			RequestID   string `json:"request_id"`
			RequestHash string `json:"request_hash"`
			SessionID   string `json:"session_id"`
			WorkspaceID string `json:"workspace_id"`
			DeviceID    string `json:"device_id"`
			ActorKind   string `json:"actor_kind"`
			BotID       string `json:"bot_id"`
			BotTaskID   string `json:"bot_task_id"`
			State       string `json:"state"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		run, created, err := database.CreateOrReplayOwnerRun(r.Context(), userID, db.CreateOwnerRunInput{
			ID:          body.ID,
			RequestID:   body.RequestID,
			RequestHash: body.RequestHash,
			SessionID:   body.SessionID,
			WorkspaceID: body.WorkspaceID,
			DeviceID:    body.DeviceID,
			ActorKind:   body.ActorKind,
			BotID:       body.BotID,
			BotTaskID:   body.BotTaskID,
			State:       body.State,
		})
		if err != nil {
			writeOwnerSyncError(w, err, run)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, run.ServerID)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, run)
	}
}

func ListOwnerRunEvents(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		runID := strings.TrimSpace(chi.URLParam(r, "runID"))
		var afterSeq int64
		if raw := strings.TrimSpace(r.URL.Query().Get("after_seq")); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed < 0 {
				writeOwnerSyncError(w, db.ErrOwnerSyncInvalid, nil)
				return
			}
			afterSeq = parsed
		}
		limit := 200
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 {
				writeOwnerSyncError(w, db.ErrOwnerSyncInvalid, nil)
				return
			}
			limit = parsed
		}
		events, err := database.ListOwnerRunEvents(r.Context(), userID, runID, afterSeq, limit)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"events": events})
	}
}

func AppendOwnerRunEvents(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		runID := strings.TrimSpace(chi.URLParam(r, "runID"))
		var body struct {
			Events []db.AppendOwnerRunEventInput `json:"events"`
		}
		if decodeJSONUpTo(w, r, &body, 512<<10) != nil {
			return
		}
		inserted, err := database.AppendOwnerRunEvents(r.Context(), userID, runID, body.Events)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"run_id":   runID,
			"inserted": inserted,
		})
	}
}
