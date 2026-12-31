package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) AutoModRules() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		rules, err := s.database.SpaceAutoModRules(r.Context(), userID, chi.URLParam(r, "spaceID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
	}
}

func (s *SpacesService) CreateAutoModRule() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body db.SpaceAutoModRuleInput
		if !decodeJSONBody(w, r, &body) {
			return
		}
		rule, err := s.database.CreateSpaceAutoModRule(r.Context(), userID, chi.URLParam(r, "spaceID"), body)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"rule": rule})
	}
}

func (s *SpacesService) UpdateAutoModRule() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body db.SpaceAutoModRuleInput
		if !decodeJSONBody(w, r, &body) {
			return
		}
		rule, err := s.database.UpdateSpaceAutoModRule(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "ruleID"), body)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rule": rule})
	}
}

func (s *SpacesService) DeleteAutoModRule() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.DeleteSpaceAutoModRule(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "ruleID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
