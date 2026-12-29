package api

import (
	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"net/http"
)

func (s *SpacesService) SpaceTeamSetups() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		setups, err := s.database.SpaceTeamSetups(r.Context(), userID, chi.URLParam(r, "spaceID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"setups": setups})
	}
}

func (s *SpacesService) SpaceTeamSetup() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input db.SpaceTeamSetupInput
		if err := decodeJSONUpTo(w, r, &input, db.MaxSpaceTaskBodyBytes); err != nil {
			return
		}
		setup, err := s.database.UpdateSpaceTeamSetup(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "teamID"), input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, setup)
	}
}

func (s *SpacesService) SpaceTaskSearch() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		query := r.URL.Query()
		hits, err := s.database.SearchSpaceTasks(r.Context(), userID, chi.URLParam(r, "spaceID"), query.Get("team"), query.Get("q"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
	}
}

func (s *SpacesService) SpaceTaskFeed() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		query := r.URL.Query()
		items, err := s.database.SpaceTaskFeed(r.Context(), userID, chi.URLParam(r, "spaceID"), query.Get("scope") == "mine", query.Get("mention"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
	}
}

func (s *SpacesService) GuardTaskContent(kind, param string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.RequireTaskContentVisible(r.Context(), userID, chi.URLParam(r, "spaceID"), kind, chi.URLParam(r, param)); err != nil {
			writeSpaceError(w, err)
			return
		}
		next(w, r)
	}
}

func (s *SpacesService) SpaceTeamOrder() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var input struct {
			TeamIDs []string `json:"team_ids"`
		}
		if err := decodeJSONUpTo(w, r, &input, 64<<10); err != nil {
			return
		}
		if err := s.database.ReorderSpaceTeams(r.Context(), userID, chi.URLParam(r, "spaceID"), input.TeamIDs); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
