package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeMemoryError(w http.ResponseWriter, err error) {
	var stale db.ArtifactStaleError
	if errors.As(err, &stale) {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "version_conflict"})
		return
	}
	writeKeyError(w, err)
}

func memoryAgent(r *http.Request) string {
	if agent := chi.URLParam(r, "agentID"); agent != "" && agent != "project" {
		return agent
	}
	return ""
}

func (s *ProjectKeyService) Memory() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		files, err := s.database.ProjectMemory(r.Context(), userID, chi.URLParam(r, "projectID"), memoryAgent(r))
		if err != nil {
			writeMemoryError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{"files": files})
	}
}

func (s *ProjectKeyService) MemoryFile() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r) {
			return
		}
		projectID, person, name := chi.URLParam(r, "projectID"), chi.URLParam(r, "person"), chi.URLParam(r, "name")
		if r.Method == http.MethodDelete {
			version, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
			if err != nil || version < 1 {
				writeMemoryError(w, db.ErrSpaceInvalid)
				return
			}
			if err := s.database.DeleteProjectMemory(r.Context(), userID, projectID, memoryAgent(r), person, name, version); err != nil {
				writeMemoryError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var body struct {
			Sealed      []byte `json:"sealed"`
			BaseVersion int64  `json:"base_version"`
		}
		if err := decodeOptionalJSON(w, r, &body, db.MaxMemorySealedBytes*2); err != nil {
			return
		}
		file, err := s.database.PutProjectMemory(r.Context(), userID, projectID, memoryAgent(r), person, name, body.Sealed, body.BaseVersion)
		if err != nil {
			writeMemoryError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, file)
	}
}
