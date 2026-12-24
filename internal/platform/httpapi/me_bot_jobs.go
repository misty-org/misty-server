package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxBotJobBodyBytes = 128 << 10

func CreateBotJob(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID           string          `json:"id"`
			SessionID    string          `json:"session_id"`
			DeviceID     string          `json:"device_id"`
			QueueEntryID string          `json:"queue_entry_id"`
			State        string          `json:"state"`
			CardVersion  int64           `json:"card_version"`
			Title        string          `json:"title"`
			PlanJSON     json.RawMessage `json:"plan_json"`
			Plan         json.RawMessage `json:"plan"`
			DoneWhenJSON json.RawMessage `json:"done_when_json"`
			DoneWhen     json.RawMessage `json:"done_when"`
			ParentJobID  string          `json:"parent_job_id"`
			OriginKind   string          `json:"origin_kind"`
			OriginBotID  string          `json:"origin_bot_id"`
		}
		if decodeJSONUpTo(w, r, &body, maxBotJobBodyBytes) != nil {
			return
		}
		deviceID := body.DeviceID
		if deviceID == "" {
			deviceID = callerBoundDeviceID(r, database, userID)
		}
		job, err := database.CreateBotJob(r.Context(), userID, db.CreateBotJobInput{
			ID:           body.ID,
			BotID:        chi.URLParam(r, "botID"),
			SessionID:    body.SessionID,
			DeviceID:     deviceID,
			QueueEntryID: body.QueueEntryID,
			State:        body.State,
			CardVersion:  body.CardVersion,
			Title:        body.Title,
			PlanJSON:     firstRawJSON(body.PlanJSON, body.Plan),
			DoneWhenJSON: firstRawJSON(body.DoneWhenJSON, body.DoneWhen),
			ParentJobID:  body.ParentJobID,
			OriginKind:   body.OriginKind,
			OriginBotID:  body.OriginBotID,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, job)
	}
}

func GetBotJob(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		if botID := chi.URLParam(r, "botID"); rp != nil && botID != "" && botID != rp.BotID {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
			return
		}
		job, err := database.GetBotJob(r.Context(), userID, chi.URLParam(r, "jobID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		if rp != nil && job.BotID != rp.BotID {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, job)
	}
}

func ListBotJobs(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		botID := chi.URLParam(r, "botID")
		if rp != nil && botID != rp.BotID {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		jobs, err := database.ListBotJobsByBot(r.Context(), userID, botID, limit)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
	}
}

func UpdateBotJobProgress(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		jobID := chi.URLParam(r, "jobID")
		if rp != nil && rp.JobID != jobID {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
			return
		}
		var body struct {
			State             string          `json:"state"`
			Title             *string         `json:"title"`
			PlanJSON          json.RawMessage `json:"plan_json"`
			Plan              json.RawMessage `json:"plan"`
			DoneWhenJSON      json.RawMessage `json:"done_when_json"`
			DoneWhen          json.RawMessage `json:"done_when"`
			RecordedFactsJSON json.RawMessage `json:"recorded_facts_json"`
			RecordedFacts     json.RawMessage `json:"recorded_facts"`
			StuckTurns        *int            `json:"stuck_turns"`
			WorkingSeconds    *int            `json:"working_seconds"`
			CostCents         *int            `json:"cost_cents"`
			TaintPrivate      *bool           `json:"taint_private"`
			TaintOutside      *bool           `json:"taint_outside"`
			TaintSources      json.RawMessage `json:"taint_sources"`
		}
		if decodeJSONUpTo(w, r, &body, maxBotJobBodyBytes) != nil {
			return
		}
		job, err := database.UpdateBotJobProgress(r.Context(), userID, jobID, db.UpdateBotJobProgressInput{
			State: body.State, Title: body.Title,
			PlanJSON:          firstRawJSON(body.PlanJSON, body.Plan),
			DoneWhenJSON:      firstRawJSON(body.DoneWhenJSON, body.DoneWhen),
			RecordedFactsJSON: firstRawJSON(body.RecordedFactsJSON, body.RecordedFacts),
			StuckTurns:        body.StuckTurns,
			WorkingSeconds:    body.WorkingSeconds, CostCents: body.CostCents,
			TaintPrivate: body.TaintPrivate, TaintOutside: body.TaintOutside, TaintSources: body.TaintSources,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, job)
	}
}

func CompleteBotJob(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		jobID := chi.URLParam(r, "jobID")
		if rp != nil && rp.JobID != jobID {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
			return
		}
		var body struct {
			State             string          `json:"state"`
			ReportJSON        json.RawMessage `json:"report_json"`
			Report            json.RawMessage `json:"report"`
			RecordedFactsJSON json.RawMessage `json:"recorded_facts_json"`
			RecordedFacts     json.RawMessage `json:"recorded_facts"`
			WorkingSeconds    int             `json:"working_seconds"`
			CostCents         int             `json:"cost_cents"`
			StopReason        string          `json:"stop_reason"`
		}
		if decodeJSONUpTo(w, r, &body, maxBotJobBodyBytes) != nil {
			return
		}
		job, err := database.CompleteBotJobWithReport(r.Context(), userID, jobID, db.CompleteBotJobInput{
			State:             body.State,
			ReportJSON:        firstRawJSON(body.ReportJSON, body.Report),
			RecordedFactsJSON: firstRawJSON(body.RecordedFactsJSON, body.RecordedFacts),
			WorkingSeconds:    body.WorkingSeconds, CostCents: body.CostCents, StopReason: body.StopReason,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, job)
	}
}

func StopBotJob(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Reason string `json:"reason"`
		}
		if decodeOptionalJSON(w, r, &body, maxJSONBodyBytes) != nil {
			return
		}
		job, err := database.StopBotJob(r.Context(), userID, chi.URLParam(r, "jobID"), body.Reason)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, job)
	}
}

func HeartbeatBotJob(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		jobID := chi.URLParam(r, "jobID")
		deviceID := ""
		if rp != nil {
			if rp.JobID != jobID {
				writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
				return
			}
			deviceID = rp.DeviceID
		} else {
			deviceID = callerBoundDeviceID(r, database, userID)
		}
		if err := database.HeartbeatBotJob(r.Context(), userID, jobID, deviceID); err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func IssueBotRunPass(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			BotID           string   `json:"bot_id"`
			DeviceID        string   `json:"device_id"`
			Capabilities    []string `json:"capabilities"`
			AllowedSpaceIDs []string `json:"allowed_space_ids"`
			TTLSeconds      int      `json:"ttl_seconds"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		deviceID := body.DeviceID
		if deviceID == "" {
			deviceID = callerBoundDeviceID(r, database, userID)
		}
		issued, err := database.IssueRunPass(r.Context(), userID, db.IssueRunPassInput{
			BotID:           body.BotID,
			JobID:           chi.URLParam(r, "jobID"),
			DeviceID:        deviceID,
			Capabilities:    body.Capabilities,
			AllowedSpaceIDs: body.AllowedSpaceIDs,
			TTL:             time.Duration(body.TTLSeconds) * time.Second,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, issued)
	}
}

func GetBotDailyUsage(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		botID := chi.URLParam(r, "botID")
		if rp != nil && botID != rp.BotID {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
			return
		}
		day := r.URL.Query().Get("day")
		usage, err := database.GetDailyUsage(r.Context(), userID, botID, day)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		headroom, err := database.CheckDailyHeadroom(r.Context(), userID, botID, usage.DayKey)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"usage": usage, "headroom": headroom})
	}
}

func ListBotAuditLog(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		events, err := database.ListBotAuditEvents(r.Context(), userID, chi.URLParam(r, "botID"), limit)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"events": events})
	}
}

func AppendBotAuditLog(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		botID := chi.URLParam(r, "botID")
		if rp != nil && rp.BotID != botID {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_forbidden"})
			return
		}
		var body struct {
			JobID       string          `json:"job_id"`
			DeviceID    string          `json:"device_id"`
			EventKind   string          `json:"event_kind"`
			Summary     string          `json:"summary"`
			DetailsJSON json.RawMessage `json:"details_json"`
		}
		if decodeJSONUpTo(w, r, &body, maxBotJobBodyBytes) != nil {
			return
		}
		if rp != nil {
			body.JobID = rp.JobID
			body.DeviceID = rp.DeviceID
		}
		ev, err := database.AppendBotAuditEvent(r.Context(), userID, db.AppendBotAuditEventInput{
			BotID: botID, JobID: body.JobID, DeviceID: body.DeviceID,
			EventKind: body.EventKind, Summary: body.Summary, DetailsJSON: body.DetailsJSON,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, ev)
	}
}
