package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeSecurityError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrSecondFactorNeeded):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "second_factor_needed"})
	case errors.Is(err, db.ErrSpaceJoinPending):
		writeJSON(w, http.StatusAccepted, map[string]string{"code": "join_pending"})
	default:
		writeSpaceError(w, err)
	}
}

func (s *SpacesService) SpaceAuditLog() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		before, err := strconv.ParseInt(defaultZero(r.URL.Query().Get("before")), 10, 64)
		if err != nil || before < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
			return
		}
		entries, err := s.database.SpaceAuditLog(r.Context(), userID, chi.URLParam(r, "spaceID"), before)
		if err != nil {
			writeSecurityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
	}
}

func (s *SpacesService) SpaceJoinRequests() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		requests, err := s.database.SpaceJoinRequests(r.Context(), userID, chi.URLParam(r, "spaceID"))
		if err != nil {
			writeSecurityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"requests": requests})
	}
}

func (s *SpacesService) DecideSpaceJoin() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Approve bool `json:"approve"`
		}
		if err := decodeJSONUpTo(w, r, &body, 1024); err != nil {
			return
		}
		if err := s.database.DecideSpaceJoin(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "userID"), body.Approve); err != nil {
			writeSecurityError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) SpaceSecurity() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if r.Method == http.MethodPut {
			var body db.SpaceSecurity
			if err := decodeJSONUpTo(w, r, &body, 1024); err != nil {
				return
			}
			settings, err := s.database.SetSpaceSecurity(r.Context(), userID, spaceID, body)
			if err != nil {
				writeSecurityError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, settings)
			return
		}
		settings, err := s.database.SpaceSecuritySettings(r.Context(), userID, spaceID)
		if err != nil {
			writeSecurityError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, settings)
	}
}
