package api

import (
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func ListOwnerBots(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListOwnerBots(r.Context(), userID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"bots": items})
	}
}

func PutOwnerBot(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID               string `json:"id"`
			HomeDeviceID     string `json:"home_device_id"`
			Name             string `json:"name"`
			Avatar           string `json:"avatar"`
			ThreadID         string `json:"thread_id"`
			Provider         string `json:"provider"`
			Model            string `json:"model"`
			Instructions     string `json:"instructions"`
			ExpectedRevision int64  `json:"expected_revision"`
			Archived         *bool  `json:"archived"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		bot, err := database.UpsertOwnerBot(r.Context(), userID, db.PutOwnerBotInput{
			ID:               body.ID,
			HomeDeviceID:     body.HomeDeviceID,
			Name:             body.Name,
			Avatar:           body.Avatar,
			ThreadID:         body.ThreadID,
			Provider:         body.Provider,
			Model:            body.Model,
			Instructions:     body.Instructions,
			ExpectedRevision: body.ExpectedRevision,
			Archived:         body.Archived,
		})
		if err != nil {
			writeOwnerSyncError(w, err, bot)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, bot.ServerID)
		writeJSON(w, http.StatusOK, bot)
	}
}
