package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) ProjectMembers() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, projectID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID")
		if r.Method == http.MethodPost {
			var input struct {
				UserID string `json:"user_id"`
				Role   string `json:"role"`
			}
			if err := decodeJSONUpTo(w, r, &input, 4096); err != nil {
				return
			}
			members, err := s.database.AddProjectMember(r.Context(), userID, spaceID, projectID, input.UserID, input.Role)
			if err != nil {
				writeProjectMemberError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"members": members})
			return
		}
		members, err := s.database.ProjectMembers(r.Context(), userID, spaceID, projectID)
		if err != nil {
			writeProjectMemberError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"members": members})
	}
}

func (s *SpacesService) ProjectMember() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, projectID, memberID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID"), chi.URLParam(r, "userID")
		if r.Method == http.MethodDelete {
			if err := s.database.RemoveProjectMember(r.Context(), userID, spaceID, projectID, memberID); err != nil {
				writeProjectMemberError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var input struct {
			Role string `json:"role"`
		}
		if err := decodeJSONUpTo(w, r, &input, 4096); err != nil {
			return
		}
		members, err := s.database.SetProjectMemberRole(r.Context(), userID, spaceID, projectID, memberID, input.Role)
		if err != nil {
			writeProjectMemberError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"members": members})
	}
}

func (s *SpacesService) ProjectRules() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, projectID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID")
		if r.Method == http.MethodPut {
			var input db.ProjectRules
			if err := decodeJSONUpTo(w, r, &input, 4096); err != nil {
				return
			}
			rules, err := s.database.SetProjectRules(r.Context(), userID, spaceID, projectID, input)
			if err != nil {
				writeProjectMemberError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, rules)
			return
		}
		rules, err := s.database.ProjectRules(r.Context(), userID, spaceID, projectID)
		if err != nil {
			writeProjectMemberError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rules)
	}
}

func (s *SpacesService) ProjectMirror() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input struct {
			MirrorURL string `json:"mirror_url"`
		}
		if err := decodeJSONUpTo(w, r, &input, 4096); err != nil {
			return
		}
		rules, err := s.database.SetProjectMirror(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "projectID"), input.MirrorURL)
		if err != nil {
			writeProjectMemberError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rules)
	}
}

func writeProjectMemberError(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrLastProjectAdmin) {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "last_project_admin"})
		return
	}
	writeSpaceError(w, err)
}
