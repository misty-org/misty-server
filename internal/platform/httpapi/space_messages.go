package api

import (
	"net/http"
	"strconv"

	"github.com/misty-org/misty-server/internal/platform/db"

	"github.com/go-chi/chi/v5"
)

func (s *SpacesService) Messages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodGet {
			before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			messages, err := s.database.SpaceMessages(r.Context(), userID, spaceID, before, limit)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
			return
		}
		var body struct {
			Content           []db.MessageSpan `json:"content"`
			ArtifactIDs       []string         `json:"artifact_ids"`
			AttachmentIDs     []string         `json:"attachment_ids"`
			LibraryItemIDs    []string         `json:"library_item_ids"`
			ReplyToMessageID  string           `json:"reply_to_message_id"`
			ThreadRootID      string           `json:"thread_root_id"`
			AlsoSendToChannel bool             `json:"also_send_to_channel"`
			Silent            bool             `json:"silent"`
			ReplyNotify       *bool            `json:"reply_notify"`
			ClientNonce       string           `json:"client_nonce"`
			InputModality     string           `json:"input_modality"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		opts := db.MessageSendOptions{
			AlsoSendToChannel: body.AlsoSendToChannel,
			Silent:            body.Silent,
			ReplyNotify:       body.ReplyNotify,
		}
		var message *db.SpaceMessage
		var err error
		if body.ThreadRootID != "" {
			message, _, err = s.database.CreateSpaceThreadReplyWithClientNonce(r.Context(), userID, spaceID, "", body.Content, body.ArtifactIDs, body.AttachmentIDs, body.ThreadRootID, body.ClientNonce, opts)
		} else {
			message, _, err = s.database.CreateSpaceMessageWithReferencesAndClientNonce(r.Context(), userID, spaceID, body.Content, body.ArtifactIDs, body.AttachmentIDs, body.ReplyToMessageID, body.ClientNonce, opts)
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		tellChat(r.Context(), s.database, message)
		writeJSON(w, http.StatusCreated, map[string]any{"message": message})
	}
}

func (s *SpacesService) Message() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, messageID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteSpaceMessage(r.Context(), userID, spaceID, messageID); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body struct {
			Content     []db.MessageSpan `json:"content"`
			ArtifactIDs []string         `json:"artifact_ids"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		message, err := s.database.UpdateSpaceMessage(r.Context(), userID, spaceID, messageID, body.Content, body.ArtifactIDs)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, message)
	}
}

func (s *SpacesService) MessageReaction() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		messageID := chi.URLParam(r, "messageID")
		emoji := chi.URLParam(r, "emoji")
		var (
			message *db.SpaceMessage
			err     error
		)
		if r.Method == http.MethodDelete {
			message, err = s.database.RemoveSpaceMessageReaction(r.Context(), userID, spaceID, messageID, emoji)
		} else {
			message, err = s.database.AddSpaceMessageReaction(r.Context(), userID, spaceID, messageID, emoji)
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, message)
	}
}

func (s *SpacesService) MarkRead() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Seq int64 `json:"seq"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if err := s.database.MarkSpaceRead(r.Context(), userID, chi.URLParam(r, "spaceID"), body.Seq); err != nil {
			writeSpaceError(w, err)
			return
		}
		clearChat(r, s.database, userID, chi.URLParam(r, "spaceID"), "")
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) MessagesAround() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		each, _ := strconv.Atoi(r.URL.Query().Get("each"))
		messages, err := s.database.SpaceMessagesAround(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), each)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
	}
}
