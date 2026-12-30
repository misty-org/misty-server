package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxOwnerAgentTurnsBody = 2 << 20

func ownerSessionParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	sessionID, err := url.PathUnescape(chi.URLParam(r, "sessionID"))
	if err != nil || sessionID == "" || len(sessionID) > 128 {
		writeOwnerSyncError(w, db.ErrOwnerSyncInvalid, nil)
		return "", false
	}
	return sessionID, true
}

func ListOwnerAgentTurns(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		sessionID, ok := ownerSessionParam(w, r)
		if !ok {
			return
		}
		var page *db.OwnerAgentTurnPage
		var err error
		if after := r.URL.Query().Get("after"); after != "" {
			change, parseErr := strconv.ParseInt(after, 10, 64)
			if parseErr != nil {
				writeOwnerSyncError(w, db.ErrOwnerSyncInvalid, nil)
				return
			}
			page, err = database.ListOwnerAgentTurnChanges(r.Context(), userID, sessionID, change)
		} else {
			page, err = database.ListOwnerAgentTurns(r.Context(), userID, sessionID, r.URL.Query().Get("before"))
		}
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, page)
	}
}

func PutOwnerAgentTurns(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		sessionID, ok := ownerSessionParam(w, r)
		if !ok {
			return
		}
		var body struct {
			Turns []struct {
				ID             string          `json:"id"`
				State          string          `json:"state"`
				Document       json.RawMessage `json:"document"`
				DeviceID       string          `json:"device_id"`
				ParentTurnID   string          `json:"parent_turn_id"`
				JobID          string          `json:"job_id"`
				BotID          string          `json:"bot_id"`
				TaintPrivate   bool            `json:"taint_private"`
				TaintOutside   bool            `json:"taint_outside"`
				TaintSources   json.RawMessage `json:"taint_sources"`
				TaintSignature string          `json:"taint_signature"`
				StartedBy      *db.StartedBy   `json:"started_by"`
				StartedAt      time.Time       `json:"started_at"`
			} `json:"turns"`
		}
		if decodeJSONUpTo(w, r, &body, maxOwnerAgentTurnsBody) != nil {
			return
		}
		turns := make([]db.PutOwnerAgentTurnInput, 0, len(body.Turns))
		for _, turn := range body.Turns {
			in := db.PutOwnerAgentTurnInput{
				ID:             turn.ID,
				State:          turn.State,
				Document:       turn.Document,
				DeviceID:       turn.DeviceID,
				ParentTurnID:   turn.ParentTurnID,
				JobID:          turn.JobID,
				BotID:          turn.BotID,
				TaintPrivate:   turn.TaintPrivate,
				TaintOutside:   turn.TaintOutside,
				TaintSources:   turn.TaintSources,
				TaintSignature: turn.TaintSignature,
				StartedBy:      turn.StartedBy,
				StartedAt:      turn.StartedAt,
			}
			turns = append(turns, in)
		}
		news, err := database.PutOwnerAgentTurns(r.Context(), userID, sessionID, turns)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		if news.NeedsYou || news.Failed || news.Completed || news.Finished {
			hostDeviceID := news.HostDeviceID
			if hostDeviceID == "" {
				hostDeviceID = callerBoundDeviceID(r, database, userID)
			}
			if news.NeedsYou {
				tellAgentsWithSeverity(r.Context(), database, userID, hostDeviceID, db.NotificationSeverityNeedsAction)
			}
			if news.Failed {
				tellAgentsWithSeverity(r.Context(), database, userID, hostDeviceID, db.NotificationSeverityFailure)
			}
			if news.Completed || (news.Finished && !news.Failed) {
				tellAgentsWithSeverity(r.Context(), database, userID, hostDeviceID, db.NotificationSeverityDone)
			}
		}
		if news.ForkedSessionID != "" {
			writeJSON(w, http.StatusOK, map[string]string{
				"forked_session_id": news.ForkedSessionID,
				"forked_title":      news.ForkedTitle,
			})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
