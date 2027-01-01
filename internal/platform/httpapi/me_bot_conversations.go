package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func ListBotConversations(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		found, err := database.BotConversations(r.Context(), userID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"conversations": found})
	}
}

func StartBotConversation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID      string `json:"id"`
			BotID   string `json:"bot_id"`
			GroupID string `json:"group_id"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		var made *db.BotConversation
		var err error
		if body.GroupID != "" {
			made, err = database.BotGroupConversation(r.Context(), userID, body.GroupID, body.BotID, body.ID)
		} else {
			made, err = database.StartBotConversation(r.Context(), userID, body.BotID)
		}
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusCreated, made)
	}
}

func ReadBotConversation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Read bool `json:"read"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if !body.Read {
			writeBotError(w, db.ErrOwnerSyncInvalid, nil)
			return
		}
		changed, err := database.ReadBotConversation(r.Context(), userID, chi.URLParam(r, "conversationID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		writeJSON(w, http.StatusOK, changed)
	}
}

func ListWaiting(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		items, err := database.Waiting(r.Context(), userID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		if rp != nil {
			// What is asked may be for the owner's eyes only. An agent learns that something waits, and for what.
			for i := range items {
				items[i].Question = nil
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func SeenWaiting(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		if err := database.SeenWaiting(r.Context(), userID, chi.URLParam(r, "itemID")); err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
