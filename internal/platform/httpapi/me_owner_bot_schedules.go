package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// ListOwnerBotSchedules returns durable schedules bound to a single owner Bot.
// Backed by owner_workflows so there is no duplicate schedule storage.
func ListOwnerBotSchedules(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		if botID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		items, err := database.ListOwnerWorkflows(r.Context(), userID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		filtered := make([]db.OwnerWorkflow, 0, len(items))
		for _, item := range items {
			if item.BotID != nil && *item.BotID == botID {
				filtered = append(filtered, item)
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"schedules": filtered})
	}
}

// PutOwnerBotSchedule creates or updates a server-persisted schedule for a Bot.
func PutOwnerBotSchedule(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		if botID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		var body struct {
			ID                string `json:"id"`
			TargetDeviceID    string `json:"target_device_id"`
			TargetWorkspaceID string `json:"target_workspace_id"`
			Name              string `json:"name"`
			PayloadBlobID     string `json:"payload_blob_id"`
			ScheduleCron      string `json:"schedule_cron"`
			Timezone          string `json:"timezone"`
			RetryLimit        int    `json:"retry_limit"`
			MissedRunPolicy   string `json:"missed_run_policy"`
			Enabled           *bool  `json:"enabled"`
			ExpectedRevision  int64  `json:"expected_revision"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		wf, err := database.UpsertOwnerWorkflow(r.Context(), userID, db.PutOwnerWorkflowInput{
			ID:                body.ID,
			BotID:             botID,
			TargetDeviceID:    body.TargetDeviceID,
			TargetWorkspaceID: body.TargetWorkspaceID,
			Name:              body.Name,
			PayloadBlobID:     body.PayloadBlobID,
			ScheduleCron:      body.ScheduleCron,
			Timezone:          body.Timezone,
			RetryLimit:        body.RetryLimit,
			MissedRunPolicy:   body.MissedRunPolicy,
			Enabled:           body.Enabled,
			ExpectedRevision:  body.ExpectedRevision,
		})
		if err != nil {
			writeOwnerSyncError(w, err, wf)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, wf.ServerID)
		writeJSON(w, http.StatusOK, wf)
	}
}

// ClaimOwnerBotScheduleRun atomically claims or updates a due occurrence for a
// Bot schedule. Duplicate claims for the same occurrence_id are idempotent.
func ClaimOwnerBotScheduleRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		scheduleID := strings.TrimSpace(chi.URLParam(r, "scheduleID"))
		if botID == "" || scheduleID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		items, err := database.ListOwnerWorkflows(r.Context(), userID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		found := false
		for _, item := range items {
			if item.ID == scheduleID && item.BotID != nil && *item.BotID == botID {
				found = true
				break
			}
		}
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		var body struct {
			ID           string `json:"id"`
			OccurrenceID string `json:"occurrence_id"`
			Status       string `json:"status"`
			ResultBlobID string `json:"result_blob_id"`
			ErrorCode    string `json:"error_code"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		run, created, err := database.ClaimOrUpdateOwnerWorkflowRun(r.Context(), userID, scheduleID, db.ClaimOwnerWorkflowRunInput{
			ID:           body.ID,
			OccurrenceID: body.OccurrenceID,
			Status:       body.Status,
			ResultBlobID: body.ResultBlobID,
			ErrorCode:    body.ErrorCode,
		})
		if err != nil {
			writeOwnerSyncError(w, err, run)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"run":     run,
			"created": created,
		})
	}
}
