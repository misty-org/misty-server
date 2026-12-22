package api

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (s *SocialService) PersonAvatar(store LibraryObjectStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authenticatedUser(w, r, s.database); !ok {
			return
		}
		avatar, err := s.database.PersonAvatarReference(r.Context(), chi.URLParam(r, "userID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if avatar.Version == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		serveAvatarObject(w, r, store, avatar.ObjectKey, avatar.Version)
	}
}
