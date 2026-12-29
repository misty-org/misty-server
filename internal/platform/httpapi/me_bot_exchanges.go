package api

import (
	"cmp"
	"encoding/json"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// allowsExchange keeps a Bot's run to the exchanges it is part of.
func allowsExchange(w http.ResponseWriter, r *http.Request, database *db.Database, rp *RunPassContext, exchangeID string) bool {
	if rp == nil || rp.BotID == "" {
		return true
	}
	found, err := database.GetBotExchange(r.Context(), rp.OwnerUserID, exchangeID)
	if err != nil {
		writeBotError(w, err, nil)
		return false
	}
	if !rp.allowsBot(found.FromBotID) && !rp.allowsBot(found.ToBotID) {
		refuseRunPass(w)
		return false
	}
	return true
}

func ListBotExchanges(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		if botID == "" {
			botID = strings.TrimSpace(r.URL.Query().Get("bot_id"))
		}
		if botID != "" && !rp.allowsBot(botID) {
			refuseRunPass(w)
			return
		}
		botID = rp.botOr(botID)
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		items, err := database.ListBotExchanges(r.Context(), userID, botID, limit)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"exchanges": items})
	}
}

func CreateBotExchange(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID           string          `json:"id"`
			Kind         string          `json:"kind"`
			FromBotID    string          `json:"from_bot_id"`
			ToBotID      string          `json:"to_bot_id"`
			FromJobID    string          `json:"from_job_id"`
			ParentRunID  string          `json:"parent_run_id"`
			DeviceID     string          `json:"device_id"`
			Prompt       string          `json:"request_text"`
			State        string          `json:"state"`
			TaintPrivate bool            `json:"taint_private"`
			TaintOutside bool            `json:"taint_outside"`
			TaintSources json.RawMessage `json:"taint_sources"`
			QuestionID   string          `json:"question_id"`
			TTLSeconds   int             `json:"ttl_seconds"`
		}
		if decodeJSONUpTo(w, r, &body, 64<<10) != nil {
			return
		}
		// The path says what kind it is, so nothing hands a job over by calling it a question.
		if last := path.Base(r.URL.Path); last == "ask" || last == "delegate" {
			body.Kind = last
		}
		// The run it comes from is a Bot's job, so it is the same id. A run only ever asks for itself.
		body.FromJobID = cmp.Or(body.FromJobID, body.ParentRunID)
		if rp != nil {
			// A chat's run has no job.
			asking := cmp.Or(rp.JobID, rp.Run.ID)
			if body.ParentRunID != "" && body.ParentRunID != asking {
				refuseRunPass(w)
				return
			}
			body.FromBotID = rp.BotID
			body.FromJobID = asking
			if body.DeviceID == "" {
				body.DeviceID = rp.DeviceID
			}
		}
		ex, err := database.CreateBotExchange(r.Context(), userID, db.CreateBotExchangeInput{
			ID: body.ID, Kind: body.Kind, FromBotID: body.FromBotID, ToBotID: body.ToBotID,
			FromJobID: body.FromJobID, DeviceID: body.DeviceID, Prompt: body.Prompt, State: body.State,
			TaintPrivate: body.TaintPrivate, TaintOutside: body.TaintOutside, TaintSources: body.TaintSources,
			QuestionID: body.QuestionID, TTL: time.Duration(body.TTLSeconds) * time.Second,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, ex)
	}
}

func GetBotExchange(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		exchangeID := chi.URLParam(r, "exchangeID")
		if !allowsExchange(w, r, database, rp, exchangeID) {
			return
		}
		ex, err := database.GetBotExchange(r.Context(), userID, exchangeID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, ex)
	}
}

func UpdateBotExchange(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		exchangeID := chi.URLParam(r, "exchangeID")
		if !allowsExchange(w, r, database, rp, exchangeID) {
			return
		}
		var body struct {
			State          string          `json:"state"`
			ToJobID        *string         `json:"to_job_id"`
			Response       *string         `json:"response"`
			WorkingSeconds *int            `json:"working_seconds"`
			CostCents      *int            `json:"cost_cents"`
			QuestionID     *string         `json:"question_id"`
			TaintPrivate   *bool           `json:"taint_private"`
			TaintOutside   *bool           `json:"taint_outside"`
			TaintSources   json.RawMessage `json:"taint_sources"`
		}
		if decodeJSONUpTo(w, r, &body, 128<<10) != nil {
			return
		}
		ex, err := database.UpdateBotExchange(r.Context(), userID, exchangeID, db.UpdateBotExchangeInput{
			State: body.State, ToJobID: body.ToJobID, Response: body.Response,
			WorkingSeconds: body.WorkingSeconds, CostCents: body.CostCents, QuestionID: body.QuestionID,
			TaintPrivate: body.TaintPrivate, TaintOutside: body.TaintOutside, TaintSources: body.TaintSources,
			ByRun: rp != nil,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, ex)
	}
}

func CancelBotExchange(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		exchangeID := chi.URLParam(r, "exchangeID")
		if !allowsExchange(w, r, database, rp, exchangeID) {
			return
		}
		var body struct {
			Reason string `json:"reason"`
		}
		if decodeOptionalJSON(w, r, &body, maxJSONBodyBytes) != nil {
			return
		}
		ex, err := database.UpdateBotExchange(r.Context(), userID, exchangeID, db.UpdateBotExchangeInput{
			State: "canceled", ByRun: rp != nil,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, ex)
	}
}
