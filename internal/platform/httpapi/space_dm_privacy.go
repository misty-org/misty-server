package api

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func (s *SpacesService) RemoveConversationMember() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		item, err := s.database.RemoveSpaceConversationMember(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "conversationID"),
			chi.URLParam(r, "userID"),
		)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"conversation": item})
	}
}

func (s *SpacesService) ConversationAvatar() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		conversationID := chi.URLParam(r, "conversationID")
		switch r.Method {
		case http.MethodGet:
			ref, err := s.database.GroupConversationAvatarReference(r.Context(), userID, spaceID, conversationID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			if ref.Version == 0 {
				writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
				return
			}
			serveAvatarObject(w, r, s.avatarStore, ref.ObjectKey, ref.Version)
		case http.MethodPut:
			data, valid := ReadAvatarPNG(w, r)
			if !valid {
				return
			}
			if s.avatarStore == nil {
				http.Error(w, "avatar storage unavailable", http.StatusServiceUnavailable)
				return
			}
			sum := sha256.Sum256(data)
			suffix := make([]byte, 8)
			if _, err := rand.Read(suffix); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			objectKey := "group-avatars/" + conversationID + "-" + hex.EncodeToString(suffix)
			if err := s.avatarStore.Put(r.Context(), objectKey, bytes.NewReader(data), LibraryObjectMetadata{
				ByteSize: int64(len(data)),
				SHA256:   hex.EncodeToString(sum[:]),
				MIMEType: "image/png",
			}); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			version, err := s.database.BumpGroupConversationAvatar(r.Context(), userID, spaceID, conversationID, objectKey)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"avatar_version": version})
		case http.MethodDelete:
			if err := s.database.RemoveGroupConversationAvatar(r.Context(), userID, spaceID, conversationID); err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"avatar_version": 0})
		default:
			w.Header().Set("Allow", "GET, PUT, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) MyDMPrivacy() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			prefs, err := s.database.GetMySpaceDMPrivacy(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, prefs)
		case http.MethodPut:
			var body db.SpaceDMPrivacy
			if !decodeJSONBody(w, r, &body) {
				return
			}
			saved, err := s.database.SetMySpaceDMPrivacy(r.Context(), userID, spaceID, body)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, saved)
		default:
			w.Header().Set("Allow", "GET, PUT")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}
