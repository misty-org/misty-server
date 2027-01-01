package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeSharedBuildChatError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrSharedBuildChatForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{
			"code":    "chat_not_shareable",
			"message": "Bot, helper, and page chats cannot be shared.",
		})
	case errors.Is(err, db.ErrSharedBuildChatNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{
			"code":    "not_found",
			"message": "This shared chat is no longer available.",
		})
	case errors.Is(err, db.ErrSharedBuildChatInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"code":    "invalid_request",
			"message": "Choose one Space and people who belong to it.",
		})
	default:
		writeSpaceError(w, err)
	}
}

// GetBuildChatShare returns the owner's current read-only share settings for a Build chat.
// Strictly human-owner only; never open to RunPass.
func GetBuildChatShare(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		sessionID, ok := ownerSessionParam(w, r)
		if !ok {
			return
		}
		state, err := database.GetBuildChatShare(r.Context(), userID, sessionID)
		if err != nil {
			writeSharedBuildChatError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, state)
	}
}

// PutBuildChatShare updates who in one Space can read the owner's Build chat. Strictly human-owner only; refuses Bot,
// helper, and page chats.
func PutBuildChatShare(database *db.Database) http.HandlerFunc {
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
			SpaceID       string   `json:"space_id"`
			ViewerUserIDs []string `json:"viewer_user_ids"`
		}
		if decodeJSONUpTo(w, r, &body, maxJSONBodyBytes) != nil {
			return
		}
		state, err := database.SetBuildChatShare(r.Context(), userID, sessionID, body.SpaceID, body.ViewerUserIDs)
		if err != nil {
			writeSharedBuildChatError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, state)
	}
}

// DeleteBuildChatShare stops sharing the owner's Build chat immediately.
// Strictly human-owner only.
func DeleteBuildChatShare(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		sessionID, ok := ownerSessionParam(w, r)
		if !ok {
			return
		}
		if err := database.DeleteBuildChatShare(r.Context(), userID, sessionID); err != nil {
			writeSharedBuildChatError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// ListSharedBuildChats lists Build chats currently shared read-only with the signed-in viewer.
// Read-only; may also be called with a RunPass scoped under `chats.list` (Private).
func ListSharedBuildChats(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		spaceID := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if spaceID != "" && !RunPassAllowsSpace(rp, spaceID) {
			writeRunDecisionError(w, db.ErrSpaceForbidden)
			return
		}
		chats, err := database.ListSharedBuildChats(r.Context(), userID, spaceID)
		if err != nil {
			writeSharedBuildChatError(w, err)
			return
		}
		if rp != nil {
			filtered := make([]db.SharedBuildChatSummary, 0, len(chats))
			for _, chat := range chats {
				if RunPassAllowsSpace(rp, chat.SpaceID) {
					filtered = append(filtered, chat)
				}
			}
			chats = filtered
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"chats": chats})
	}
}

// ListSharedBuildChatTurns returns strictly sanitized turns for a Build chat shared read-only with the viewer.
// Separate from owner turn routes; no write route exists. May be read with a RunPass under `chats.read` (Private).
func ListSharedBuildChatTurns(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, rp, ok := authenticatedUserOrRunPass(w, r, database)
		if !ok {
			return
		}
		sessionID, ok := ownerSessionParam(w, r)
		if !ok {
			return
		}
		var after *int64
		if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				writeSharedBuildChatError(w, db.ErrSharedBuildChatInvalid)
				return
			}
			after = &parsed
		}
		page, err := database.ListSharedBuildChatTurns(r.Context(), userID, sessionID, r.URL.Query().Get("before"), after)
		if err != nil {
			writeSharedBuildChatError(w, err)
			return
		}
		if rp != nil && !RunPassAllowsSpace(rp, page.Chat.SpaceID) {
			writeRunDecisionError(w, db.ErrSpaceForbidden)
			return
		}
		if rp != nil && rp.Run != nil {
			if err := database.NoteRunOutside(r.Context(), rp.Run.RootRunID); err != nil {
				writeSharedBuildChatError(w, err)
				return
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, page)
	}
}
