package api

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) ScheduledMessages() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			items, err := s.database.ListScheduledMessages(r.Context(), userID, r.URL.Query().Get("space_id"))
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"scheduled_messages": items})
			return
		}
		var body struct {
			SpaceID          string           `json:"space_id"`
			ConversationID   string           `json:"conversation_id"`
			ThreadRootID     string           `json:"thread_root_id"`
			Content          []db.MessageSpan `json:"content"`
			ArtifactIDs      []string         `json:"artifact_ids"`
			AttachmentIDs    []string         `json:"attachment_ids"`
			ReplyToMessageID string           `json:"reply_to_message_id"`
			Silent           bool             `json:"silent"`
			SendAt           time.Time        `json:"send_at"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, err := s.database.CreateScheduledMessage(r.Context(), userID, db.NewScheduledMessage{
			SpaceID:          body.SpaceID,
			ConversationID:   body.ConversationID,
			ThreadRootID:     body.ThreadRootID,
			Content:          body.Content,
			ArtifactIDs:      body.ArtifactIDs,
			AttachmentIDs:    body.AttachmentIDs,
			ReplyToMessageID: body.ReplyToMessageID,
			Silent:           body.Silent,
			SendAt:           body.SendAt,
		})
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, item)
	}
}

func (s *SpacesService) ScheduledMessage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		id := chi.URLParam(r, "scheduledID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteScheduledMessage(r.Context(), userID, id); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body struct {
			Content []db.MessageSpan `json:"content"`
			SendAt  *time.Time       `json:"send_at"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, err := s.database.UpdateScheduledMessage(r.Context(), userID, id, body.Content, body.SendAt)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, item)
	}
}

func (s *SpacesService) SendScheduledMessageNow() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		msg, err := s.database.SendScheduledMessageNow(r.Context(), userID, chi.URLParam(r, "scheduledID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		tellChat(r.Context(), s.database, msg)
		writeJSON(w, http.StatusCreated, map[string]any{"message": msg})
	}
}

func (s *SpacesService) MessageReminders() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if r.Method == http.MethodGet {
			items, err := s.database.ListMessageReminders(r.Context(), userID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"reminders": items})
			return
		}
		var body struct {
			SpaceID   string    `json:"space_id"`
			MessageID string    `json:"message_id"`
			Note      string    `json:"note"`
			RemindAt  time.Time `json:"remind_at"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		item, err := s.database.CreateMessageReminder(r.Context(), userID, body.SpaceID, body.MessageID, body.Note, body.RemindAt)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, item)
	}
}

func (s *SpacesService) DeleteMessageReminder() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.DeleteMessageReminder(r.Context(), userID, chi.URLParam(r, "reminderID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
