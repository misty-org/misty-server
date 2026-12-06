package api

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxLiveBodyBytes = int64(80 << 20)

func liveBranch(r *http.Request) (string, bool) {
	branch, err := url.PathUnescape(chi.URLParam(r, "branch"))
	return branch, err == nil && branch != ""
}

func writeLiveError(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrLiveNotYours) {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "branch_forbidden"})
		return
	}
	writeKeyError(w, err)
}

func (s *ProjectKeyService) LiveBranch() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		branch, ok := liveBranch(r)
		if !ok {
			writeLiveError(w, db.ErrSpaceInvalid)
			return
		}
		projectID := chi.URLParam(r, "projectID")
		if r.Method == http.MethodGet {
			since, err := strconv.ParseInt(defaultZero(r.URL.Query().Get("since")), 10, 64)
			if err != nil || since < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_cursor"})
				return
			}
			state, err := s.database.LiveBranch(r.Context(), userID, projectID, branch, since)
			if err != nil {
				writeLiveError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, http.StatusOK, state)
			return
		}
		if !requireDevice(w, r) {
			return
		}
		var body struct {
			Updates [][]byte `json:"updates"`
		}
		if err := decodeOptionalJSON(w, r, &body, maxLiveBodyBytes); err != nil {
			return
		}
		last, err := s.database.AppendLiveUpdates(r.Context(), userID, deviceOf(r), projectID, branch, body.Updates)
		if err != nil {
			writeLiveError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]int64{"id": last})
	}
}

func (s *ProjectKeyService) LiveSnapshot() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		branch, ok := liveBranch(r)
		if !ok {
			writeLiveError(w, db.ErrSpaceInvalid)
			return
		}
		var body struct {
			CoversID int64  `json:"covers_id"`
			Sealed   []byte `json:"sealed"`
		}
		if err := decodeOptionalJSON(w, r, &body, maxLiveBodyBytes); err != nil {
			return
		}
		if err := s.database.PutLiveSnapshot(r.Context(), userID, deviceOf(r), chi.URLParam(r, "projectID"), branch, body.CoversID, body.Sealed); err != nil {
			writeLiveError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *ProjectKeyService) LivePresence() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		projectID := chi.URLParam(r, "projectID")
		if r.Method == http.MethodGet {
			presence, err := s.database.LivePresence(r.Context(), userID, projectID)
			if err != nil {
				writeLiveError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, http.StatusOK, map[string]any{"presence": presence})
			return
		}
		if !requireDevice(w, r) {
			return
		}
		var body struct {
			Sealed []byte `json:"sealed"`
		}
		if err := decodeOptionalJSON(w, r, &body, 16<<10); err != nil {
			return
		}
		if err := s.database.PutLivePresence(r.Context(), userID, deviceOf(r), projectID, body.Sealed); err != nil {
			writeLiveError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
