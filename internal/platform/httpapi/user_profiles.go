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

func UpdateProfile(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body db.UserProfilePatch
		if !decodeJSONBody(w, r, &body) {
			return
		}
		profile, err := database.UpdateUserProfile(r.Context(), userID, body)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if realtime != nil {
			go realtime.PublishStatus(userID)
		}
		writeJSON(w, http.StatusOK, profile)
	}
}

func UpdateActivity(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Activity string `json:"activity"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		saved, err := database.SetUserActivity(r.Context(), userID, body.Activity)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if realtime != nil {
			go realtime.PublishStatus(userID)
		}
		writeJSON(w, http.StatusOK, map[string]any{"activity": saved})
	}
}

func PersonNote(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		targetID := chi.URLParam(r, "userID")
		switch r.Method {
		case http.MethodGet:
			note, err := database.GetPersonNote(r.Context(), userID, targetID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"user_id": targetID, "note": note})
		case http.MethodPut:
			var body struct {
				Note string `json:"note"`
			}
			if !decodeJSONBody(w, r, &body) {
				return
			}
			saved, err := database.SetPersonNote(r.Context(), userID, targetID, body.Note)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"user_id": targetID, "note": saved})
		default:
			w.Header().Set("Allow", "GET, PUT")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) UpdateSpaceProfile() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Nickname string `json:"nickname"`
		}
		if !decodeJSONBody(w, r, &body) {
			return
		}
		saved, err := s.database.UpdateSpaceMemberNickname(r.Context(), userID, chi.URLParam(r, "spaceID"), body.Nickname)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"nickname": saved})
	}
}

func (s *SpacesService) SpaceMemberOwnAvatar() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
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
			objectKey := "space-avatars/" + spaceID + "/" + userID + "-" + hex.EncodeToString(suffix)
			if err := s.avatarStore.Put(r.Context(), objectKey, bytes.NewReader(data), LibraryObjectMetadata{
				ByteSize: int64(len(data)),
				SHA256:   hex.EncodeToString(sum[:]),
				MIMEType: "image/png",
			}); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			version, err := s.database.BumpSpaceMemberAvatar(r.Context(), userID, spaceID, objectKey)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"space_avatar_version": version})
		case http.MethodDelete:
			if err := s.database.RemoveSpaceMemberAvatar(r.Context(), userID, spaceID); err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"space_avatar_version": 0})
		default:
			w.Header().Set("Allow", "PUT, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}
