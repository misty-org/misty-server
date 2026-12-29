package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func GetWorkSync(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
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
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}

		var body struct {
			ExpectedRevision int64           `json:"expected_revision"`
			Workspaces       json.RawMessage `json:"workspaces"`
		}
		if decodeJSONUpTo(w, r, &body, db.MaxWorkSyncColumnBytes+maxJSONBodyBytes) != nil {
			return
		}

		snap, err := database.PutWorkSync(
			r.Context(),
			userID,
			db.PutWorkSyncInput{
				ExpectedRevision: body.ExpectedRevision,
				Workspaces:       body.Workspaces,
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
