package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/agentrules"
	"github.com/misty-org/misty-server/internal/permit"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// runDevice is the computer a run belongs to: the confirmed one behind this session.
func runDevice(w http.ResponseWriter, r *http.Request, database *db.Database) (string, string, bool) {
	userID, ok := requireHumanOwner(w, r, database)
	if !ok {
		return "", "", false
	}
	deviceID, ok := sessionDevice(w, r, database, userID)
	return userID, deviceID, ok
}

func StartRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, deviceID, ok := runDevice(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID             string       `json:"id"`
			Kind           string       `json:"kind"`
			BotID          string       `json:"bot_id"`
			JobID          string       `json:"job_id"`
			SessionID      string       `json:"session_id"`
			Title          string       `json:"title"`
			ParentRunID    string       `json:"parent_run_id"`
			ContinuesRunID string       `json:"continues_run_id"`
			ExchangeID     string       `json:"exchange_id"`
			Given          permit.Given `json:"given"`
		}
		if decodeJSONUpTo(w, r, &body, 2*permit.MaxGiven) != nil {
			return
		}
		started, err := database.StartRun(r.Context(), userID, db.StartRunInput{
			ID: body.ID, Kind: body.Kind, BotID: body.BotID, JobID: body.JobID, SessionID: body.SessionID, Title: body.Title,
			ParentRunID: body.ParentRunID, DeviceID: deviceID, Given: body.Given,
			ContinuesRunID: body.ContinuesRunID, ExchangeID: body.ExchangeID,
		})
		answerRun(w, http.StatusCreated, started, err)
	}
}

// NarrowRun takes something back from a run while it works, and from all it started.
func NarrowRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var to permit.Given
		if decodeJSONUpTo(w, r, &to, permit.MaxGiven) != nil {
			return
		}
		run, err := database.NarrowRun(r.Context(), userID, chi.URLParam(r, "runID"), to)
		answerRun(w, http.StatusOK, run, err)
	}
}

func RenewRunPass(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, deviceID, ok := runDevice(w, r, database)
		if !ok {
			return
		}
		renewed, err := database.RenewRunPass(r.Context(), userID, chi.URLParam(r, "runID"), deviceID)
		answerRun(w, http.StatusOK, renewed, err)
	}
}

func UpdateRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, deviceID, ok := runDevice(w, r, database)
		if !ok {
			return
		}
		var body struct {
			State       string `json:"state"`
			SecondsUsed *int   `json:"seconds_used"`
			CentsUsed   *int   `json:"cents_used"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		run, err := database.UpdateRun(r.Context(), userID, chi.URLParam(r, "runID"), deviceID,
			db.RunPatch{State: body.State, SecondsUsed: body.SecondsUsed, CentsUsed: body.CentsUsed})
		answerRun(w, http.StatusOK, run, err)
	}
}

// GetRun tells how one of the owner's runs is doing: still going, over, or stopped.
func GetRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		run, err := database.OwnerRun(r.Context(), userID, chi.URLParam(r, "runID"))
		answerRun(w, http.StatusOK, run, err)
	}
}

// StopRun works from any of the owner's devices, for the run and everything around it, or only for what it started.
func StopRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			OnlyBranch bool `json:"only_branch"`
		}
		if decodeOptionalJSON(w, r, &body, maxJSONBodyBytes) != nil {
			return
		}
		stop := database.StopRun
		if body.OnlyBranch {
			stop = database.StopRunBranch
		}
		if err := stop(r.Context(), userID, chi.URLParam(r, "runID")); err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func ListRuns(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		runs, err := database.OwnerRuns(r.Context(), userID, r.URL.Query().Get("active") == "1")
		answerRun(w, http.StatusOK, map[string]any{"runs": runs}, err)
	}
}

// CheckRun answers a run that asks whether it may do something. The app asks before it does anything by itself.
func CheckRun(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rp, ok := requireRunPass(w, r)
		if !ok {
			return
		}
		var body struct {
			Action      string   `json:"action"`
			Page        string   `json:"page"`
			Rule        string   `json:"rule"`
			SpaceID     string   `json:"space_id"`
			Place       string   `json:"place"`
			Audience    string   `json:"audience"`
			OutsideText bool     `json:"outside_text"`
			ReadOutside []string `json:"read_outside"`
			WebSources  []string `json:"web_sources"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		outsideSources := append(append([]string(nil), body.ReadOutside...), body.WebSources...)
		request := db.RunRequest{
			Tool:           body.Action,
			Page:           body.Page,
			Rule:           body.Rule,
			SpaceID:        body.SpaceID,
			Audience:       body.Audience,
			OutsideText:    body.OutsideText || len(outsideSources) > 0,
			OutsideSources: outsideSources,
		}
		if body.Place != "" {
			kind, id, named := strings.Cut(body.Place, ":")
			if !named || id == "" {
				_ = rejectInvalidJSON(w)
				return
			}
			request.Places = map[string][]string{kind: {id}}
		}
		decision, err := database.CheckRun(r.Context(), rp.Run, request)
		if err != nil {
			writeRunDecisionError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, struct {
			agentrules.Answer
			Version   string `json:"version"`
			SpaceName string `json:"space_name"`
			Kept      bool   `json:"kept"`
		}{decision.Answer, decision.Version, decision.SpaceName, decision.Kept})
	}
}

// RunPagePermit is how a run reads a page's permit in plain words.
func RunPagePermit(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rp, ok := requireRunPass(w, r)
		if !ok {
			return
		}
		query := r.URL.Query()
		permit, err := database.RunPagePermit(r.Context(), rp.Run, query.Get("space_id"), query.Get("page"))
		if err != nil {
			writeRunDecisionError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"page": permit.Page, "space_id": permit.SpaceID, "version": permit.Version, "text": permit.Text})
	}
}

// RunPermit gives a run its permit again, after someone changed the rules while it was going.
func RunPermit(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rp, ok := requireRunPass(w, r)
		if !ok {
			return
		}
		permit, err := database.RunPermit(r.Context(), rp.Run)
		if err != nil {
			writeRunDecisionError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, permit)
	}
}

func requireRunPass(w http.ResponseWriter, r *http.Request) (*RunPassContext, bool) {
	rp, ok := RunPassFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "run_pass_required"})
	}
	return rp, ok
}

func answerRun(w http.ResponseWriter, status int, body any, err error) {
	if err != nil {
		writeBotError(w, err, nil)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, body)
}
