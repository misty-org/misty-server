package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) SpaceNote() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		noteID := chi.URLParam(r, "noteID")
		note, err := s.database.SpaceNoteByID(r.Context(), userID, noteID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if note.SpaceID != chi.URLParam(r, "spaceID") {
			writeSpaceError(w, db.ErrSpaceNotFound)
			return
		}
		writeJSON(w, http.StatusOK, note)
	}
}
