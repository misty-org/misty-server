package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) ThreadReplies() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if _, hasBefore := r.URL.Query()["before"]; hasBefore {
			before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
			messages, hasOlder, err := s.database.SpaceThreadReplies(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), before, limit)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"messages": messages, "has_older": hasOlder})
			return
		}
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		messages, err := s.database.SpaceThreadRepliesAfter(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), after, limit)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": messages})
	}
}

func (s *SpacesService) ThreadRead() http.HandlerFunc {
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
		if err := s.database.MarkSpaceThreadRead(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), body.Seq); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) Threads() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodPost {
			var body struct {
				ConversationID string           `json:"conversation_id"`
				RootMessageID  string           `json:"root_message_id"`
				Name           string           `json:"name"`
				IsPrivate      bool             `json:"is_private"`
				MemberUserIDs  []string         `json:"member_user_ids"`
				Content        []db.MessageSpan `json:"content"`
				TagIDs         []string         `json:"tag_ids"`
				AttachmentIDs  []string         `json:"attachment_ids"`
			}
			if decodeJSON(w, r, &body) != nil {
				return
			}
			thread, err := s.database.StartNamedThread(r.Context(), userID, spaceID, body.ConversationID, body.RootMessageID, body.Name, body.IsPrivate, body.MemberUserIDs, body.Content, body.TagIDs, body.AttachmentIDs)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"thread": thread})
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if r.URL.Query().Get("scope") == "channel" {
			conversationID := r.URL.Query().Get("conversation_id")
			includeClosed := r.URL.Query().Get("include_closed") == "1" || r.URL.Query().Get("include_closed") == "true"
			threads, err := s.database.ChannelThreads(r.Context(), userID, spaceID, conversationID, includeClosed, limit)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
			return
		}
		threads, err := s.database.SpaceThreads(r.Context(), userID, spaceID, limit)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
	}
}

func (s *SpacesService) GetThread() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		thread, err := s.database.SpaceThreadByRoot(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"thread": thread})
	}
}

func (s *SpacesService) UpdateThread() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Name           *string `json:"name"`
			State          *string `json:"state"`
			AutoCloseHours *int    `json:"auto_close_hours"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		thread, err := s.database.UpdateSpaceThread(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), db.ThreadUpdateInput{
			Name:           body.Name,
			State:          body.State,
			AutoCloseHours: body.AutoCloseHours,
		})
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"thread": thread})
	}
}

func (s *SpacesService) ThreadFollow() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		following := r.Method == http.MethodPut || r.Method == http.MethodPost
		if err := s.database.SetThreadFollow(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), following); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) ThreadMute() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		muted := r.Method == http.MethodPut || r.Method == http.MethodPost
		if err := s.database.SetThreadMuted(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), muted); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) ThreadMembers() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, rootID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID")
		if r.Method == http.MethodDelete {
			if err := s.database.RemovePrivateThreadMember(r.Context(), userID, spaceID, rootID, chi.URLParam(r, "userID")); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body struct {
			UserIDs []string `json:"user_ids"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		added, err := s.database.AddPrivateThreadMembers(r.Context(), userID, spaceID, rootID, body.UserIDs)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"added_user_ids": added})
	}
}
