package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxTaskBatchImportBodyBytes = 4 << 20 // 4 MiB

func (s *SpacesService) ImportSpaceTasks() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		var input db.SpaceTaskBatchImportInput
		if err := decodeJSONUpTo(w, r, &input, maxTaskBatchImportBodyBytes); err != nil {
			return
		}
		result, err := s.database.BatchImportSpaceTasks(r.Context(), userID, spaceID, input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, result)
	}
}

func (s *SpacesService) UndoSpaceTasksImport() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		batchID := chi.URLParam(r, "batchID")
		result, err := s.database.UndoSpaceTaskImportBatch(r.Context(), userID, spaceID, batchID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}
