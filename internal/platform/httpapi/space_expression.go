package api

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

const (
	maxCustomEmojiBytes = 512 << 10
	maxStickerBytes     = 1 << 20
)

func detectExpressionImage(data []byte) (mimeType string, animated bool, ok bool) {
	if len(data) < 12 {
		return "", false, false
	}
	// PNG
	if bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "image/png", false, true
	}
	// GIF (GIF87a / GIF89a)
	if bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")) {
		return "image/gif", true, true
	}
	// WebP (RIFF....WEBP)
	if bytes.HasPrefix(data, []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		anim := bytes.Contains(data[:min(len(data), 1024)], []byte("ANIM"))
		return "image/webp", anim, true
	}
	return "", false, false
}

func randomHexID(prefix string) (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(buf), nil
}

func (s *SpacesService) SpaceEmoji() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			items, err := s.database.SpaceCustomEmojiList(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"emoji": items})
		case http.MethodPost:
			if s.avatarStore == nil {
				http.Error(w, "object storage unavailable", http.StatusServiceUnavailable)
				return
			}
			name := strings.TrimSpace(r.URL.Query().Get("name"))
			r.Body = http.MaxBytesReader(w, r.Body, maxCustomEmojiBytes+1)
			data, err := io.ReadAll(r.Body)
			if err != nil || len(data) == 0 || len(data) > maxCustomEmojiBytes {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "file_too_large"})
				return
			}
			mimeType, animated, valid := detectExpressionImage(data)
			if !valid {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_image"})
				return
			}
			id, err := randomHexID("ce_")
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			objectKey := "space-emoji/" + spaceID + "/" + id
			sum := sha256.Sum256(data)
			if err := s.avatarStore.Put(r.Context(), objectKey, bytes.NewReader(data), LibraryObjectMetadata{
				ByteSize: int64(len(data)),
				SHA256:   hex.EncodeToString(sum[:]),
				MIMEType: mimeType,
			}); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			created, err := s.database.CreateSpaceCustomEmoji(r.Context(), userID, spaceID, id, name, mimeType, objectKey, animated)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"emoji": created})
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) DeleteSpaceEmoji() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.DeleteSpaceCustomEmoji(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "emojiID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) SpaceEmojiImage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		ref, err := s.database.SpaceCustomEmojiObjectRef(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "emojiID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		serveExpressionObject(w, r, s.avatarStore, ref.ObjectKey, ref.MIMEType)
	}
}

func (s *SpacesService) SpaceStickers() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		switch r.Method {
		case http.MethodGet:
			items, err := s.database.SpaceStickersList(r.Context(), userID, spaceID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"stickers": items})
		case http.MethodPost:
			if s.avatarStore == nil {
				http.Error(w, "object storage unavailable", http.StatusServiceUnavailable)
				return
			}
			name := strings.TrimSpace(r.URL.Query().Get("name"))
			tags := strings.TrimSpace(r.URL.Query().Get("tags"))
			r.Body = http.MaxBytesReader(w, r.Body, maxStickerBytes+1)
			data, err := io.ReadAll(r.Body)
			if err != nil || len(data) == 0 || len(data) > maxStickerBytes {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "file_too_large"})
				return
			}
			mimeType, animated, valid := detectExpressionImage(data)
			if !valid {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_image"})
				return
			}
			id, err := randomHexID("stk_")
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			objectKey := "space-stickers/" + spaceID + "/" + id
			sum := sha256.Sum256(data)
			if err := s.avatarStore.Put(r.Context(), objectKey, bytes.NewReader(data), LibraryObjectMetadata{
				ByteSize: int64(len(data)),
				SHA256:   hex.EncodeToString(sum[:]),
				MIMEType: mimeType,
			}); err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			created, err := s.database.CreateSpaceSticker(r.Context(), userID, spaceID, id, name, tags, mimeType, objectKey, animated)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{"sticker": created})
		default:
			w.Header().Set("Allow", "GET, POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func (s *SpacesService) DeleteSpaceSticker() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		if err := s.database.DeleteSpaceSticker(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "stickerID")); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) SpaceStickerImage() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		ref, err := s.database.SpaceStickerObjectRef(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "stickerID"))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		serveExpressionObject(w, r, s.avatarStore, ref.ObjectKey, ref.MIMEType)
	}
}

func (s *SpacesService) MyEmojiFavorites() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		switch r.Method {
		case http.MethodGet:
			favs, err := s.database.UserEmojiFavorites(r.Context(), userID)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			writeJSON(w, http.StatusOK, map[string]any{"favorites": favs})
		case http.MethodPut:
			var body struct {
				Favorites []string `json:"favorites"`
			}
			if !decodeJSONBody(w, r, &body) {
				return
			}
			saved, err := s.database.SetUserEmojiFavorites(r.Context(), userID, body.Favorites)
			if err != nil {
				writeSpaceError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"favorites": saved})
		default:
			w.Header().Set("Allow", "GET, PUT")
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}

func serveExpressionObject(w http.ResponseWriter, r *http.Request, store LibraryObjectStore, objectKey, mimeType string) {
	if store == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	reader, _, err := store.Open(r.Context(), objectKey)
	if err != nil {
		if errors.Is(err, ErrLibraryObjectNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, reader)
}
