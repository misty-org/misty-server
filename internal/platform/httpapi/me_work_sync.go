package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func GetWorkSync(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, err := sessionUserID(r, database)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if userID == "" {
			http.Error(w, "not authenticated", http.StatusUnauthorized)
			return
		}

		snap, err := database.GetWorkSync(r.Context(), userID)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, snap)
	}
}

func PutWorkSync(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, err := sessionUserID(r, database)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if userID == "" {
			http.Error(w, "not authenticated", http.StatusUnauthorized)
			return
		}

		var body struct {
			ExpectedRevision   int64           `json:"expected_revision"`
			Workspaces         json.RawMessage `json:"workspaces"`
			Tabs               json.RawMessage `json:"tabs"`
			Bots               json.RawMessage `json:"bots"`
			Presets            json.RawMessage `json:"presets"`
			WorkspaceOverrides json.RawMessage `json:"workspace_overrides"`
			AutomationOwners   json.RawMessage `json:"automation_owners"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}

		snap, err := database.PutWorkSyncV2(
			r.Context(),
			userID,
			db.PutWorkSyncInput{
				ExpectedRevision:   body.ExpectedRevision,
				Workspaces:         body.Workspaces,
				Tabs:               body.Tabs,
				Bots:               body.Bots,
				Presets:            body.Presets,
				WorkspaceOverrides: body.WorkspaceOverrides,
				AutomationOwners:   body.AutomationOwners,
			},
		)
		if errors.Is(err, db.ErrWorkSyncInvalid) {
			http.Error(w, "invalid work sync payload", http.StatusBadRequest)
			return
		}
		if errors.Is(err, db.ErrWorkSyncConflict) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":   "revision_conflict",
				"current": snap,
			})
			return
		}
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, snap)
	}
}
