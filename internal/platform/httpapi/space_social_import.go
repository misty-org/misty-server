package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxSocialBatchImportBodyBytes = 16 << 20 // 16 MiB

func (s *SpacesService) ImportSpaceChannels() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		var input db.SpaceSocialBatchImportInput
		if err := decodeJSONUpTo(w, r, &input, maxSocialBatchImportBodyBytes); err != nil {
			return
		}
		result, err := s.database.BatchImportSpaceChannels(r.Context(), userID, spaceID, input)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, result)
	}
}

func (s *SpacesService) UndoSpaceChannelsImport() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		batchID := chi.URLParam(r, "batchID")
		result, err := s.database.UndoSpaceSocialImportBatch(r.Context(), userID, spaceID, batchID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}
