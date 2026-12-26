package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) TeamMembers() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, teamID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "teamID")
		if r.Method == http.MethodPost {
			var input struct {
				UserID string `json:"user_id"`
				Role   string `json:"role"`
			}
			if err := decodeJSONUpTo(w, r, &input, 4096); err != nil {
				return
			}
			members, err := s.database.AddTeamMember(r.Context(), userID, spaceID, teamID, input.UserID, input.Role)
			if err != nil {
				writeTeamMemberError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"members": members})
			return
		}
		members, err := s.database.TeamMembers(r.Context(), userID, spaceID, teamID)
		if err != nil {
			writeTeamMemberError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"members": members})
	}
}

func (s *SpacesService) TeamMember() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID, teamID, memberID := chi.URLParam(r, "spaceID"), chi.URLParam(r, "teamID"), chi.URLParam(r, "userID")
		if r.Method == http.MethodDelete {
			if err := s.database.RemoveTeamMember(r.Context(), userID, spaceID, teamID, memberID); err != nil {
				writeTeamMemberError(w, err)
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
		members, err := s.database.SetTeamMemberRole(r.Context(), userID, spaceID, teamID, memberID, input.Role)
		if err != nil {
			writeTeamMemberError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"members": members})
	}
}

func writeTeamMemberError(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrLastTeamAdmin) {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "last_team_admin"})
		return
	}
	writeSpaceError(w, err)
}
