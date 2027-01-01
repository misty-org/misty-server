package api

import (
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type sharedChatCall struct {
	w                 http.ResponseWriter
	r                 *http.Request
	userID, sessionID string
}

func (c sharedChatCall) answer(value any, err error) {
	if err != nil {
		writeSharedBuildChatError(c.w, err)
		return
	}
	c.w.Header().Set("Cache-Control", "no-store")
	if value == nil {
		c.w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(c.w, http.StatusOK, value)
}

// sharedChat lets a signed-in person through, never an agent's pass. Who they are to the chat is checked in the store.
func sharedChat(database *db.Database, handle func(sharedChatCall)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		sessionID, ok := ownerSessionParam(w, r)
		if !ok {
			return
		}
		handle(sharedChatCall{w: w, r: r, userID: userID, sessionID: sessionID})
	}
}

// SharedBuildChatTogether answers with who is here.
func SharedBuildChatTogether(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		together, err := database.SharedBuildChatTogether(c.r.Context(), c.userID, c.sessionID)
		if err != nil {
			c.answer(nil, err)
			return
		}
		c.answer(together, nil)
	})
}

// HereInSharedBuildChat keeps the person shown as here.
func HereInSharedBuildChat(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		var body struct {
			Here bool `json:"here"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, maxJSONBodyBytes) != nil {
			return
		}
		c.answer(nil, database.HereInSharedBuildChat(c.r.Context(), c.userID, c.sessionID, body.Here))
	})
}

// HandOverSharedBuildChat tells someone the chat is shared with that it is theirs to carry on with, in their own copy.
func HandOverSharedBuildChat(database *db.Database) http.HandlerFunc {
	return sharedChat(database, func(c sharedChatCall) {
		var body struct {
			UserID string `json:"user_id"`
			On     bool   `json:"on"`
		}
		if decodeJSONUpTo(c.w, c.r, &body, maxJSONBodyBytes) != nil {
			return
		}
		state, err := database.HandOverSharedBuildChat(c.r.Context(), c.userID, c.sessionID, body.UserID, body.On)
		if err != nil {
			c.answer(nil, err)
			return
		}
		c.answer(state, nil)
	})
}
