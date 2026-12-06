package api

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeSnapshotError(w http.ResponseWriter, err error) {
	if errors.Is(err, db.ErrSpaceConflict) {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "snapshot_exists"})
		return
	}
	writeKeyError(w, err)
}

func (s *ProjectKeyService) Snapshots() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		projectID := chi.URLParam(r, "projectID")
		if r.Method == http.MethodGet {
			snapshots, err := s.database.ChatSnapshots(r.Context(), userID, projectID)
			if err != nil {
				writeSnapshotError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, http.StatusOK, map[string]any{"snapshots": snapshots})
			return
		}
		if !requireDevice(w, r) {
			return
		}
		var body struct {
			ID   string `json:"id"`
			Head []byte `json:"head"`
			Body []byte `json:"body"`
		}
		if err := decodeOptionalJSON(w, r, &body, (db.MaxSnapshotHeadBytes+db.MaxSnapshotBodyBytes)*2); err != nil {
			return
		}
		snapshot, err := s.database.AddChatSnapshot(r.Context(), userID, projectID, body.ID, body.Head, body.Body)
		if err != nil {
			writeSnapshotError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, snapshot)
	}
}

func (s *ProjectKeyService) Snapshot() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		projectID, snapshotID := chi.URLParam(r, "projectID"), chi.URLParam(r, "snapshotID")
		if r.Method == http.MethodGet {
			snapshot, err := s.database.ChatSnapshot(r.Context(), userID, projectID, snapshotID)
			if err != nil {
				writeSnapshotError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "private, no-store")
			writeJSON(w, http.StatusOK, snapshot)
			return
		}
		if !requireDevice(w, r) {
			return
		}
		if err := s.database.DeleteChatSnapshot(r.Context(), userID, projectID, snapshotID); err != nil {
			writeSnapshotError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
