package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/spaces"
)

const (
	elevenLabsURL     = "https://api.elevenlabs.io/v1"
	voiceTokenSeconds = 900
	voiceTokenTimeout = 15 * time.Second
	voiceKeyMaxLength = 256
)

var errElevenLabsRefused = errors.New("elevenlabs_refused")

var voiceTokenKinds = map[string]bool{"realtime_scribe": true, "tts_websocket": true}

func (s *SpacesService) SpaceVoiceKey() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		key := ""
		if r.Method == http.MethodPut {
			var body struct {
				Key string `json:"key"`
			}
			if decodeJSON(w, r, &body) != nil {
				return
			}
			key = strings.TrimSpace(body.Key)
			if key == "" || len(key) > voiceKeyMaxLength {
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "message": "That doesn't look like an ElevenLabs key."})
				return
			}
			if err := s.database.RequireSpacePermission(r.Context(), userID, chi.URLParam(r, "spaceID"), spaces.PermissionAdministrator); err != nil {
				writeSpaceError(w, err)
				return
			}
			if _, err := mintVoiceToken(r.Context(), key, "realtime_scribe"); err != nil {
				writeVoiceUpstreamError(w, err)
				return
			}
		}
		if err := s.database.SetSpaceVoiceKey(r.Context(), userID, chi.URLParam(r, "spaceID"), key); err != nil {
			writeSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpacesService) SpaceVoiceToken() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		var body struct {
			Kind string `json:"kind"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if !voiceTokenKinds[body.Kind] {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		if s.inCall == nil || !s.inCall(userID, spaceID) {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "voice_not_in_call", "message": "Add the orchestrator to a call first."})
			return
		}
		key, err := s.database.SpaceVoiceKey(r.Context(), userID, spaceID)
		if errors.Is(err, db.ErrSpaceVoiceKeyMissing) {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "voice_key_missing", "message": "This Space has no ElevenLabs key yet."})
			return
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if err := s.database.CountSpaceVoiceUse(r.Context(), userID, spaceID, body.Kind); err != nil {
			if errors.Is(err, db.ErrSpaceVoiceLimit) {
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "voice_limit_reached", "message": "You've used today's voice turns in this Space."})
				return
			}
			writeSpaceError(w, err)
			return
		}
		token, err := mintVoiceToken(r.Context(), key, body.Kind)
		if err != nil {
			writeVoiceUpstreamError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"token": token, "seconds": voiceTokenSeconds})
	}
}

func (s *SpacesService) SpaceDictationToken() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		spaceID := chi.URLParam(r, "spaceID")
		key, err := s.database.SpaceVoiceKey(r.Context(), userID, spaceID)
		if errors.Is(err, db.ErrSpaceVoiceKeyMissing) {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "voice_key_missing", "message": "This Space has no ElevenLabs key yet."})
			return
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if err := s.database.CountSpaceVoiceUse(r.Context(), userID, spaceID, "realtime_scribe"); err != nil {
			if errors.Is(err, db.ErrSpaceVoiceLimit) {
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "voice_limit_reached", "message": "You've used today's voice turns in this Space."})
				return
			}
			writeSpaceError(w, err)
			return
		}
		token, err := mintVoiceToken(r.Context(), key, "realtime_scribe")
		if err != nil {
			writeVoiceUpstreamError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"token": token, "seconds": voiceTokenSeconds})
	}
}

func writeVoiceUpstreamError(w http.ResponseWriter, err error) {
	if errors.Is(err, errElevenLabsRefused) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "voice_key_refused", "message": "ElevenLabs refused this key."})
		return
	}
	log.Printf("voice: ElevenLabs token: %v", err)
	writeJSON(w, http.StatusBadGateway, map[string]string{"code": "voice_upstream_failed", "message": "ElevenLabs couldn't be reached."})
}

func mintVoiceToken(parent context.Context, key, kind string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, voiceTokenTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, elevenLabsURL+"/single-use-token/"+kind, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("xi-api-key", key)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return "", errElevenLabsRefused
	}
	var out struct {
		Token string `json:"token"`
	}
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return "", errors.New("ElevenLabs answered " + http.StatusText(response.StatusCode))
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", errors.New("ElevenLabs sent no token")
	}
	return out.Token, nil
}
