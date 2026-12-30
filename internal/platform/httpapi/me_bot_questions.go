package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func CreateBotQuestion(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID            string          `json:"id"`
			BotID         string          `json:"bot_id"`
			JobID         string          `json:"job_id"`
			Action        string          `json:"action"`
			Summary       string          `json:"summary"`
			DetailsJSON   json.RawMessage `json:"details_json"`
			TaintSources  json.RawMessage `json:"taint_sources"`
			Audience      string          `json:"audience"`
			TargetVersion int64           `json:"target_version"`
			TTLSeconds    int             `json:"ttl_seconds"`
			Kind          string          `json:"kind"`
			RunID         string          `json:"run_id"`
			SessionID     string          `json:"session_id"`
			Page          string          `json:"page"`
			Rule          string          `json:"rule"`
			SpaceID       string          `json:"space_id"`
			Place         string          `json:"place"`
		}
		if decodeJSONUpTo(w, r, &body, 64<<10) != nil {
			return
		}
		if rp != nil {
			body.BotID, body.JobID, body.RunID, body.SessionID = rp.BotID, rp.JobID, rp.Run.ID, rp.SessionID
		}
		q, err := database.CreateBotQuestion(r.Context(), userID, db.CreateBotQuestionInput{
			ID:            body.ID,
			BotID:         body.BotID,
			JobID:         body.JobID,
			Action:        body.Action,
			Summary:       body.Summary,
			DetailsJSON:   body.DetailsJSON,
			TaintSources:  body.TaintSources,
			Audience:      body.Audience,
			TargetVersion: body.TargetVersion,
			TTL:           time.Duration(body.TTLSeconds) * time.Second,
			Kind:          body.Kind,
			RunID:         body.RunID,
			SessionID:     body.SessionID,
			Page:          body.Page,
			Rule:          body.Rule,
			SpaceID:       body.SpaceID,
			Place:         body.Place,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		hostDeviceID := q.DeviceID
		if hostDeviceID == "" && rp != nil {
			hostDeviceID = rp.DeviceID
		}
		if hostDeviceID == "" {
			hostDeviceID = callerBoundDeviceID(r, database, userID)
		}
		tellAgentsWithSeverity(r.Context(), database, userID, hostDeviceID, db.NotificationSeverityNeedsAction)
		writeJSON(w, http.StatusCreated, q)
	}
}

func ListPendingBotQuestions(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListPendingBotQuestions(r.Context(), userID, r.URL.Query().Get("bot_id"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"questions": items})
	}
}

func GetBotQuestion(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		q, err := database.GetBotQuestion(r.Context(), userID, chi.URLParam(r, "questionID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, q)
	}
}

// WithdrawBotQuestion is how a run takes back a question it no longer needs answered.
func WithdrawBotQuestion(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rp, ok := requireRunPass(w, r)
		if !ok {
			return
		}
		q, err := database.WithdrawBotQuestion(r.Context(), rp.OwnerUserID, chi.URLParam(r, "questionID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		hostDeviceID := q.DeviceID
		if hostDeviceID == "" {
			hostDeviceID = rp.DeviceID
		}
		tellAgentsWithSeverity(r.Context(), database, rp.OwnerUserID, hostDeviceID, db.NotificationSeverityNeedsAction)
		writeJSON(w, http.StatusOK, q)
	}
}

func AnswerBotQuestion(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Decision        string          `json:"decision"`
			DeviceID        string          `json:"device_id"`
			AnswerSignature string          `json:"answer_signature"`
			SignedPayload   json.RawMessage `json:"signed_payload"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		deviceID := body.DeviceID
		if deviceID == "" {
			deviceID = callerBoundDeviceID(r, database, userID)
		}
		q, err := database.AnswerBotQuestion(r.Context(), userID, chi.URLParam(r, "questionID"), db.AnswerBotQuestionInput{
			Decision:        body.Decision,
			DeviceID:        deviceID,
			AnswerSignature: body.AnswerSignature,
			SignedPayload:   body.SignedPayload,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, q)
	}
}
