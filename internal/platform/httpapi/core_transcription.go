package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	coreTranscriptionSeconds      = 900
	coreTranscriptionCentsPerHour = 39
	coreTranscriptionTimeout      = 15 * time.Second
	CoreTranscriptionCents        = (coreTranscriptionCentsPerHour*coreTranscriptionSeconds*coreMarkupPercent + 3600*100 - 1) / (3600 * 100)
)

func (c *CoreRelay) TranscriptionToken() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, c.database)
		if !ok {
			return
		}
		if c.config.ElevenLabsKey == "" {
			writeCoreUnavailable(w)
			return
		}
		access, err := c.database.CoreAccessFor(r.Context(), userID)
		if err != nil {
			log.Printf("core: read access for %s: %v", userID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		if !access.MayUsePaid() {
			writeCoreModelNotAllowed(w)
			return
		}
		token, err := c.realtimeScribeToken(r.Context())
		if err != nil {
			if r.Context().Err() == nil {
				log.Printf("core: ElevenLabs token: %v", err)
				writeJSON(w, http.StatusBadGateway, map[string]string{"code": "core_upstream_failed"})
			}
			return
		}
		id, err := security.GenerateSecureToken()
		if err == nil {
			err = c.charge(userID, db.CoreChargeTranscribe, id, CoreTranscriptionCents)
		}
		if err != nil {
			log.Printf("core: charge %s for a transcription token: %v", userID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"token": token, "seconds": coreTranscriptionSeconds})
	}
}

type coreUpstreamError struct {
	status int
}

func (e coreUpstreamError) Error() string {
	return "ElevenLabs answered " + http.StatusText(e.status)
}

func (c *CoreRelay) realtimeScribeToken(parent context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(parent, coreTranscriptionTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.ElevenLabsURL+"/single-use-token/realtime_scribe", nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("xi-api-key", c.config.ElevenLabsKey)
	response, err := c.client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return "", coreUpstreamError{status: response.StatusCode}
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", coreUpstreamError{status: http.StatusBadGateway}
	}
	return out.Token, nil
}
