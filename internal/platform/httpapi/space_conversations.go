package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) Conversations() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodGet {
			items, everyoneUnread, err := s.database.SpaceConversationsWithUnread(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			categories, err := s.database.SpaceChannelCategories(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"conversations": items, "categories": categories, "everyone_unread_count": everyoneUnread})
			return
		}
		var body struct {
			Title        string                          `json:"title"`
			Participants []db.SpaceActorRef              `json:"participants"`
			Overwrites   []db.SpaceConversationOverwrite `json:"overwrites"`
			Kind         string                          `json:"kind"`
			Audience     string                          `json:"audience"`
			AgentID      string                          `json:"agent_id"`
			CategoryID   string                          `json:"category_id"`
			UserID       string                          `json:"user_id"`
			Repository   string                          `json:"repository_url"`
			Branch       string                          `json:"repository_default_branch"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, created, err := s.database.CreateSpaceChannel(r.Context(), userID, spaceID, db.NewSpaceChannel{
			Title: body.Title, Kind: body.Kind, Audience: body.Audience, AgentID: body.AgentID, CategoryID: body.CategoryID,
			PeerUserID: body.UserID, Participants: body.Participants, Overwrites: body.Overwrites,
			Repository: db.ChannelRepository{URL: body.Repository, DefaultBranch: body.Branch},
		})
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		status := http.StatusCreated
		if !created {
			status = http.StatusOK
		}
		writeJSON(w, status, item)
	}
}

func (s *SpacesService) HideConversation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.HideSpaceConversation(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) ShareConversationWithSpace() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Overwrites []db.SpaceConversationOverwrite `json:"overwrites"`
		}
		if decodeOptionalJSON(w, r, &body, maxJSONBodyBytes) != nil {
			return
		}
		item, err := s.database.MakeSpaceChannelMulti(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"), body.Overwrites)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}

func (s *SpacesService) Conversation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		conversationID := chi.URLParam(r, "conversationID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteOrClearSpaceConversation(
				r.Context(), userID, spaceID, conversationID,
			); err != nil {
				writeSpaceError(w, err)
				return
			}
			endVoiceChannelCall(r.Context(), spaceID, conversationID)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPatch {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Title    string `json:"title"`
			Archived *bool  `json:"archived"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if body.Archived != nil && body.Title == "" {
			item, err := s.database.ArchiveSpaceConversation(r.Context(), userID, spaceID, conversationID, *body.Archived)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, item)
			return
		}
		item, err := s.database.UpdateSpaceConversation(r.Context(), userID, spaceID, conversationID, body.Title)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if body.Archived != nil {
			item, err = s.database.ArchiveSpaceConversation(r.Context(), userID, spaceID, conversationID, *body.Archived)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, item)
	}
}

func (s *SpacesService) ConversationMessages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		conversationID := chi.URLParam(r, "conversationID")
		if r.Method == http.MethodGet {
			before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			messages, err := s.database.SpaceConversationMessages(r.Context(), userID, spaceID, conversationID, before, limit)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
			return
		}
		var body struct {
			Content          []db.MessageSpan `json:"content"`
			ArtifactIDs      []string         `json:"artifact_ids"`
			AttachmentIDs    []string         `json:"attachment_ids"`
			LibraryItemIDs   []string         `json:"library_item_ids"`
			ReplyToMessageID string           `json:"reply_to_message_id"`
			ThreadRootID     string           `json:"thread_root_id"`
			ClientNonce      string           `json:"client_nonce"`
			InputModality    string           `json:"input_modality"`
			SenderAgentID    string           `json:"sender_agent_id"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		var message *db.SpaceMessage
		var err error
		if strings.TrimSpace(body.SenderAgentID) != "" {
			message, _, err = s.database.CreateBadgedAgentMessage(r.Context(), userID, spaceID, conversationID, body.SenderAgentID, body.Content, body.ArtifactIDs, body.AttachmentIDs, body.ReplyToMessageID, body.ThreadRootID, body.ClientNonce)
		} else if body.ThreadRootID != "" {
			message, _, err = s.database.CreateSpaceThreadReplyWithClientNonce(r.Context(), userID, spaceID, conversationID, body.Content, body.ArtifactIDs, body.AttachmentIDs, body.ThreadRootID, body.ClientNonce)
		} else {
			message, _, err = s.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(r.Context(), userID, spaceID, conversationID, body.Content, body.ArtifactIDs, body.AttachmentIDs, body.ReplyToMessageID, body.ClientNonce)
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message": message})
	}
}

func (s *SpacesService) ConversationMessage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		conversationID := chi.URLParam(r, "conversationID")
		messageID := chi.URLParam(r, "messageID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteSpaceConversationMessage(r.Context(), userID, spaceID, conversationID, messageID); err != nil {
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
		message, err := s.database.UpdateSpaceConversationMessage(r.Context(), userID, spaceID, conversationID, messageID, body.Content, body.ArtifactIDs)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, message)
	}
}

func (s *SpacesService) ConversationMessageReaction() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		conversationID := chi.URLParam(r, "conversationID")
		messageID := chi.URLParam(r, "messageID")
		emoji := chi.URLParam(r, "emoji")
		var (
			message *db.SpaceMessage
			err     error
		)
		if r.Method == http.MethodDelete {
			message, err = s.database.RemoveSpaceConversationMessageReaction(r.Context(), userID, spaceID, conversationID, messageID, emoji)
		} else {
			message, err = s.database.AddSpaceConversationMessageReaction(r.Context(), userID, spaceID, conversationID, messageID, emoji)
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, message)
	}
}
