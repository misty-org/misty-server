package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeCommentError(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrSpaceConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "comment_has_replies"})
		return
	}
	writeKeyError(w, err)
}

func (s *ProjectKeyService) Comments() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		projectID := chi.URLParam(r, "projectID")
		if r.Method == http.MethodGet {
			comments, err := s.database.BranchComments(r.Context(), userID, projectID, r.URL.Query().Get("branch"))
			if err != nil {
				writeCommentError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, http.StatusOK, map[string]any{"comments": comments})
			return
		}
		if !requireDevice(w, r) {
			return
		}
		var body struct {
			Branch  string `json:"branch"`
			ReplyTo *int64 `json:"reply_to"`
			Sealed  []byte `json:"sealed"`
		}
		if err := decodeOptionalJSON(w, r, &body, db.MaxCommentSealedBytes*2); err != nil {
			return
		}
		comment, err := s.database.AddBranchComment(r.Context(), userID, projectID, body.Branch, body.ReplyTo, body.Sealed)
		if err != nil {
			writeCommentError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, comment)
	}
}

func (s *ProjectKeyService) Comment() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		id, err := strconv.ParseInt(chi.URLParam(r, "commentID"), 10, 64)
		if err != nil || id < 1 {
			writeCommentError(w, db.ErrSpaceInvalid)
			return
		}
		if err := s.database.DeleteBranchComment(r.Context(), userID, chi.URLParam(r, "projectID"), id); err != nil {
			writeCommentError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
