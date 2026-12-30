package api

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// CreateSpaceBotMention records an owner-only Bot @mention in a Space chat.
// Only Bots owned by the signed-in viewer are accepted. No reply is posted
// automatically; drafts stay private until explicitly reviewed and published.
func (s *SpacesService) CreateSpaceBotMention() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := strings.TrimSpace(chi.URLParam(r, "spaceID"))
		messageID := strings.TrimSpace(chi.URLParam(r, "messageID"))
		var body struct {
			ID             string `json:"id"`
			BotID          string `json:"bot_id"`
			ConversationID string `json:"conversation_id"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		mention, created, err := s.database.CreateOwnerBotMention(r.Context(), userID, db.CreateOwnerBotMentionInput{
			ID:              body.ID,
			BotID:           body.BotID,
			SpaceID:         spaceID,
			ConversationID:  body.ConversationID,
			SourceMessageID: messageID,
		})
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, mention.ServerID)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeJSON(w, status, map[string]any{
			"mention": mention,
			"created": created,
		})
	}
}

func ListOwnerBotMentions(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		items, err := database.ListOwnerBotMentions(r.Context(), userID, botID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"mentions": items})
	}
}

func UpdateOwnerBotMention(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		mentionID := strings.TrimSpace(chi.URLParam(r, "mentionID"))
		var body struct {
			Status           string  `json:"status"`
			DraftBody        *string `json:"draft_body"`
			ExpectedRevision int64   `json:"expected_revision"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		mention, err := database.UpdateOwnerBotMention(r.Context(), userID, botID, mentionID, db.UpdateOwnerBotMentionInput{
			Status:           body.Status,
			DraftBody:        body.DraftBody,
			ExpectedRevision: body.ExpectedRevision,
		})
		if err != nil {
			writeOwnerSyncError(w, err, mention)
			return
		}
		if mention.Status == "draft_ready" {
			hostDeviceID := ""
			if rp, ok := RunPassFromContext(r.Context()); ok && rp.DeviceID != "" {
				hostDeviceID = rp.DeviceID
			}
			if hostDeviceID == "" {
				hostDeviceID = callerBoundDeviceID(r, database, userID)
			}
			tellAgentsWithSeverity(r.Context(), database, userID, hostDeviceID, db.NotificationSeverityNeedsAction)
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, mention.ServerID)
		writeJSON(w, http.StatusOK, mention)
	}
}

// PublishOwnerBotMention publishes an owner-reviewed Bot draft reply back into
// the originating Space chat/conversation with explicit attribution.
func PublishOwnerBotMention(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		botID := strings.TrimSpace(chi.URLParam(r, "botID"))
		mentionID := strings.TrimSpace(chi.URLParam(r, "mentionID"))
		var body struct {
			Body        string `json:"body"`
			ClientNonce string `json:"client_nonce"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		mention, err := database.GetOwnerBotMention(r.Context(), userID, botID, mentionID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		if mention.Status == "published" {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "conflict", "mention": mention})
			return
		}
		text := strings.TrimSpace(body.Body)
		if text == "" {
			text = strings.TrimSpace(mention.DraftBody)
		}
		if text == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		content := []db.MessageSpan{{Type: "text", Text: text}}
		nonce := strings.TrimSpace(body.ClientNonce)
		if nonce == "" {
			nonce = "bmen_pub_" + mention.ID
		}
		var msg *db.SpaceMessage
		if mention.ConversationID != "" {
			msg, _, err = database.CreateSpaceThreadReplyWithClientNonce(
				r.Context(), userID, mention.SpaceID, mention.ConversationID,
				content, nil, nil, mention.SourceMessageID, nonce,
			)
		} else {
			msg, _, err = database.CreateSpaceMessageWithReferencesAndClientNonce(
				r.Context(), userID, mention.SpaceID,
				content, nil, nil, mention.SourceMessageID, nonce,
			)
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		tellChat(r.Context(), database, msg)
		updated, err := database.MarkOwnerBotMentionPublished(r.Context(), userID, botID, mentionID, msg.ID)
		if err != nil {
			writeOwnerSyncError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, updated.ServerID)
		writeJSON(w, http.StatusOK, map[string]any{
			"mention": updated,
			"message": msg,
		})
	}
}
