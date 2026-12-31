package api

import (
	"net/http"
	"strconv"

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
			items, everyoneUnread, everyoneMentions, err := s.database.SpaceConversationsWithCounts(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			categories, err := s.database.SpaceChannelCategories(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"conversations":          items,
				"categories":             categories,
				"everyone_unread_count":  everyoneUnread,
				"everyone_mention_count": everyoneMentions,
			})
			return
		}
		var body struct {
			Title              string                          `json:"title"`
			Topic              string                          `json:"topic"`
			Participants       []db.SpaceActorRef              `json:"participants"`
			ParticipantUserIDs []string                        `json:"participant_user_ids"`
			Overwrites         []db.SpaceConversationOverwrite `json:"overwrites"`
			Kind               string                          `json:"kind"`
			Audience           string                          `json:"audience"`
			IsAnnouncement     bool                            `json:"is_announcement"`
			ForumGuidelines    string                          `json:"forum_guidelines"`
			ForumRequireTag    bool                            `json:"forum_require_tag"`
			ForumDefaultLayout string                          `json:"forum_default_layout"`
			CategoryID         string                          `json:"category_id"`
			UserID             string                          `json:"user_id"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, created, err := s.database.CreateSpaceChannel(r.Context(), userID, spaceID, db.NewSpaceChannel{
			Title: body.Title, Topic: body.Topic, Kind: body.Kind, Audience: body.Audience, IsAnnouncement: body.IsAnnouncement,
			ForumGuidelines: body.ForumGuidelines, ForumRequireTag: body.ForumRequireTag, ForumDefaultLayout: body.ForumDefaultLayout,
			CategoryID: body.CategoryID,
			PeerUserID: body.UserID, ParticipantUserIDs: body.ParticipantUserIDs, Participants: body.Participants, Overwrites: body.Overwrites,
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

func (s *SpacesService) JoinConversation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		item, err := s.database.JoinSpaceConversation(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}

func (s *SpacesService) LeaveConversation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.LeaveSpaceConversation(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) AddConversationMembers() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			UserIDs []string `json:"user_ids"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, added, err := s.database.AddSpaceConversationMembers(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"), body.UserIDs)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"conversation": item, "added_user_ids": added})
	}
}

func (s *SpacesService) ArchiveConversation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Archived bool `json:"archived"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, err := s.database.SetSpaceConversationArchived(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"), body.Archived)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}

func (s *SpacesService) DuplicateConversation() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Title string `json:"title"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if decodeJSON(w, r, &body) != nil {
				return
			}
		}
		item, err := s.database.DuplicateSpaceConversation(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"), body.Title)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, item)
	}
}

func (s *SpacesService) CategoryOverwrites() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Overwrites []db.SpaceConversationOverwrite `json:"overwrites"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, err := s.database.SetSpaceChannelCategoryOverwrites(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "categoryID"), body.Overwrites)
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
			Title     *string `json:"title"`
			Topic     *string `json:"topic"`
			UserLimit *int    `json:"user_limit"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		var item *db.SpaceConversation
		var err error
		if body.Title != nil || body.Topic != nil {
			item, err = s.database.UpdateSpaceConversationDetails(r.Context(), userID, spaceID, conversationID, body.Title, body.Topic)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
		}
		if body.UserLimit != nil {
			item, err = s.database.SetVoiceChannelUserLimit(r.Context(), userID, spaceID, conversationID, *body.UserLimit)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
		}
		if item == nil {
			writeSpaceError(w, db.ErrSpaceInvalid)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}

func (s *SpacesService) VoiceChannelStatus() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Status string `json:"status"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		item, err := s.database.SetVoiceChannelStatus(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "conversationID"),
			body.Status,
		)
		if err != nil {
			writeSpaceError(w, err)
			return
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
			message, _, err = s.database.CreateSpaceThreadReplyWithClientNonce(r.Context(), userID, spaceID, conversationID, body.Content, body.ArtifactIDs, body.AttachmentIDs, body.ThreadRootID, body.ClientNonce, opts)
		} else {
			message, _, err = s.database.CreateSpaceConversationMessageWithReferencesAndClientNonce(r.Context(), userID, spaceID, conversationID, body.Content, body.ArtifactIDs, body.AttachmentIDs, body.ReplyToMessageID, body.ClientNonce, opts)
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		tellChat(r.Context(), s.database, message)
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
