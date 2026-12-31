package api

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
)

func (s *SpacesService) ForumSettings() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Guidelines    *string `json:"forum_guidelines"`
			RequireTag    *bool   `json:"forum_require_tag"`
			DefaultLayout *string `json:"forum_default_layout"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		conv, err := s.database.UpdateForumSettings(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"), body.Guidelines, body.RequireTag, body.DefaultLayout)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, conv)
	}
}

func (s *SpacesService) ForumTags() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		conversationID := chi.URLParam(r, "conversationID")
		if r.Method == http.MethodDelete {
			if err := s.database.DeleteForumTag(r.Context(), userID, spaceID, conversationID, chi.URLParam(r, "tagID")); err != nil {
				writeSpaceError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body struct {
			Name      string `json:"name"`
			Emoji     string `json:"emoji"`
			Moderated bool   `json:"moderated"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		tag, err := s.database.CreateForumTag(r.Context(), userID, spaceID, conversationID, body.Name, body.Emoji, body.Moderated)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, tag)
	}
}

func (s *SpacesService) ForumPosts() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		includeClosed := r.URL.Query().Get("include_closed") == "1" || r.URL.Query().Get("include_closed") == "true"
		posts, err := s.database.ForumPosts(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "conversationID"), r.URL.Query().Get("sort"), r.URL.Query().Get("tag"), r.URL.Query().Get("q"), includeClosed, limit)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"posts": posts})
	}
}

func (s *SpacesService) ThreadTags() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			TagIDs []string `json:"tag_ids"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		thread, err := s.database.SetThreadTags(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "messageID"), body.TagIDs)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"thread": thread})
	}
}
