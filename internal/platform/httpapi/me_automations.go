package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxAutomationBodyBytes = 64 << 10

func ListBotAutomations(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		q := r.URL.Query()
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		if botID == "" {
			botID = strings.TrimSpace(q.Get("bot_id"))
		}
		if rp != nil {
			if botID != "" && botID != rp.BotID {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
				return
			}
			botID = rp.BotID
		}
		includeDeleted := q.Get("include_deleted") == "true" || q.Get("include_deleted") == "1"
		items, err := database.ListBotAutomations(r.Context(), userID, botID, includeDeleted)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"automations": items})
	}
}

func CreateBotAutomation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID                string          `json:"id"`
			BotID             string          `json:"bot_id"`
			DeviceID          string          `json:"device_id"`
			Name              string          `json:"name"`
			CronExpr          string          `json:"cron_expr"`
			Timezone          string          `json:"timezone"`
			Enabled           *bool           `json:"enabled"`
			Prompt            string          `json:"instructions"`
			ScriptText        string          `json:"script_text"`
			ScriptToolsJSON   json.RawMessage `json:"script_tools_json"`
			ScriptApprovalSig string          `json:"script_approval_sig"`
			ApprovedDeviceID  string          `json:"approved_device_id"`
			TimeLimitSeconds  int             `json:"time_limit_seconds"`
			NextRunAt         *time.Time      `json:"next_run_at"`
			LateAfter         *time.Time      `json:"late_after"`
		}
		if decodeJSONUpTo(w, r, &body, maxAutomationBodyBytes) != nil {
			return
		}
		botID := chi.URLParam(r, "botID")
		if botID == "" {
			botID = body.BotID
		}
		creator := "owner"
		approvedDev := body.ApprovedDeviceID
		if rp != nil {
			creator = "bot"
			botID = rp.BotID
			approvedDev = ""
		} else if approvedDev == "" {
			approvedDev = callerBoundDeviceID(r, database, userID)
		}
		auto, err := database.CreateBotAutomation(r.Context(), userID, db.CreateBotAutomationInput{
			ID: body.ID, BotID: botID, DeviceID: body.DeviceID, Name: body.Name, CronExpr: body.CronExpr,
			Timezone: body.Timezone, Enabled: body.Enabled, Prompt: body.Prompt, ScriptText: body.ScriptText,
			ScriptToolsJSON: body.ScriptToolsJSON, ScriptApprovalSig: body.ScriptApprovalSig,
			ApprovedDeviceID: approvedDev, TimeLimitSeconds: body.TimeLimitSeconds,
			CreatorKind: creator, NextRunAt: body.NextRunAt, LateAfter: body.LateAfter,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, auto)
	}
}

func UpdateBotAutomation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			BotID             string          `json:"bot_id"`
			DeviceID          *string         `json:"device_id"`
			Name              *string         `json:"name"`
			CronExpr          *string         `json:"cron_expr"`
			Timezone          *string         `json:"timezone"`
			Enabled           *bool           `json:"enabled"`
			Prompt            *string         `json:"instructions"`
			ScriptText        *string         `json:"script_text"`
			ScriptToolsJSON   json.RawMessage `json:"script_tools_json"`
			ScriptApprovalSig string          `json:"script_approval_sig"`
			ApprovedDeviceID  string          `json:"approved_device_id"`
			TimeLimitSeconds  *int            `json:"time_limit_seconds"`
			NextRunAt         *time.Time      `json:"next_run_at"`
			LateAfter         *time.Time      `json:"late_after"`
			ExpectedRevision  int64           `json:"expected_revision"`
		}
		if decodeJSONUpTo(w, r, &body, maxAutomationBodyBytes) != nil {
			return
		}
		autoID := chi.URLParam(r, "automationID")
		reqBotID := strings.TrimSpace(body.BotID)
		if rp != nil || reqBotID != "" {
			existing, err := database.GetBotAutomation(r.Context(), userID, autoID)
			if err != nil {
				writeBotError(w, err, nil)
				return
			}
			if rp != nil && existing.BotID != rp.BotID {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
				return
			}
			if reqBotID != "" && existing.BotID != reqBotID {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "bot_mismatch"})
				return
			}
		}
		actor := "owner"
		approvedDev := body.ApprovedDeviceID
		if rp != nil {
			actor = "bot"
			approvedDev = ""
		} else if approvedDev == "" {
			approvedDev = callerBoundDeviceID(r, database, userID)
		}
		auto, err := database.UpdateBotAutomation(r.Context(), userID, autoID, db.UpdateBotAutomationInput{
			DeviceID: body.DeviceID, Name: body.Name, CronExpr: body.CronExpr, Timezone: body.Timezone,
			Enabled: body.Enabled, Prompt: body.Prompt, ScriptText: body.ScriptText, ScriptToolsJSON: body.ScriptToolsJSON,
			ScriptApprovalSig: body.ScriptApprovalSig, ApprovedDeviceID: approvedDev,
			TimeLimitSeconds: body.TimeLimitSeconds, NextRunAt: body.NextRunAt, LateAfter: body.LateAfter,
			ExpectedRevision: body.ExpectedRevision, ActorKind: actor,
		})
		if err != nil {
			writeBotError(w, err, auto)
			return
		}
		writeJSON(w, http.StatusOK, auto)
	}
}

func DeleteBotAutomation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		if err := database.SoftDeleteBotAutomation(r.Context(), userID, chi.URLParam(r, "automationID")); err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func ApproveAutomationScript(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			DeviceID          string `json:"device_id"`
			ScriptApprovalSig string `json:"script_approval_sig"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		deviceID := body.DeviceID
		if deviceID == "" {
			deviceID = callerBoundDeviceID(r, database, userID)
		}
		auto, err := database.ApproveAutomationScript(r.Context(), userID, chi.URLParam(r, "automationID"), deviceID, body.ScriptApprovalSig)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, auto)
	}
}

func ClaimAutomationRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, bound, ok := queueRequester(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ScheduledFor time.Time `json:"scheduled_for"`
			MissedCount  int       `json:"missed_count"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		run, err := database.ClaimAutomationRun(r.Context(), userID, chi.URLParam(r, "automationID"), bound.DeviceID, body.ScheduledFor, body.MissedCount)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, run)
	}
}

func RecordAutomationRunResult(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			State             string     `json:"state"`
			JobID             string     `json:"job_id"`
			ScheduledFor      *time.Time `json:"scheduled_for"`
			StdoutExcerpt     string     `json:"stdout_excerpt"`
			ErrorText         string     `json:"error_text"`
			NextRunAt         *time.Time `json:"next_run_at"`
			LateAfter         *time.Time `json:"late_after"`
			WatchSnapshotHash *string    `json:"watch_snapshot_hash"`
			WatchSnapshotText *string    `json:"watch_snapshot_text"`
		}
		if decodeJSONUpTo(w, r, &body, maxAutomationBodyBytes) != nil {
			return
		}
		expectedBotID := ""
		if rp != nil {
			expectedBotID = rp.BotID
		}
		outcome, err := database.RecordAutomationRunResult(r.Context(), userID, chi.URLParam(r, "runID"), db.AutomationRunResultInput{
			State: body.State, JobID: body.JobID, ExpectedBotID: expectedBotID,
			StdoutExcerpt: body.StdoutExcerpt, ErrorText: body.ErrorText,
			NextRunAt: body.NextRunAt, LateAfter: body.LateAfter,
			WatchSnapshotHash: body.WatchSnapshotHash, WatchSnapshotText: body.WatchSnapshotText,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		if outcome.NotifyOwner {
			tellAgents(r.Context(), database, userID, true)
		}
		writeJSON(w, http.StatusOK, outcome)
	}
}

func ListAutomationRuns(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		autoID := chi.URLParam(r, "automationID")
		if rp != nil {
			existing, err := database.GetBotAutomation(r.Context(), userID, autoID)
			if err != nil {
				writeBotError(w, err, nil)
				return
			}
			if existing.BotID != rp.BotID {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
				return
			}
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		runs, err := database.ListAutomationRuns(r.Context(), userID, autoID, limit)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
	}
}
