package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxBotCardBodyBytes = 64 << 10

func ListOwnerBots(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListOwnerBots(r.Context(), userID)
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"bots": items})
	}
}

func callerBoundDeviceID(r *http.Request, database *db.Database, userID string) string {
	hash := currentSessionHash(r)
	if hash == "" {
		return ""
	}
	bound, err := database.SessionBinding(r.Context(), userID, hash)
	if err != nil {
		return ""
	}
	return bound.DeviceID
}

func PutOwnerBot(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			ID                 string          `json:"id"`
			DefaultDeviceID    string          `json:"default_device_id"`
			UsualSpaceID       string          `json:"usual_space_id"`
			Name               string          `json:"name"`
			Avatar             string          `json:"avatar"`
			ThreadID           string          `json:"thread_id"`
			Provider           string          `json:"provider"`
			Model              string          `json:"model"`
			Instructions       string          `json:"instructions"`
			PermissionMode     string          `json:"permission_mode"`
			DailyMinutesLimit  *int            `json:"daily_minutes_limit"`
			DailyUSDLimitCents *int            `json:"daily_usd_limit_cents"`
			CardVersion        int64           `json:"card_version"`
			CardJSON           json.RawMessage `json:"card_json"`
			CardSignature      string          `json:"card_signature"`
			SignedByDeviceID   string          `json:"signed_by_device_id"`
			RequiresReconfirm  *bool           `json:"requires_reconfirm"`
			Disabled           *bool           `json:"disabled"`
			IsLead             *bool           `json:"is_lead"`
			ExpectedRevision   int64           `json:"expected_revision"`
			Archived           *bool           `json:"archived"`
		}
		if decodeJSONUpTo(w, r, &body, maxBotCardBodyBytes) != nil {
			return
		}
		callerDevice := callerBoundDeviceID(r, database, userID)
		bot, err := database.UpsertOwnerBot(r.Context(), userID, db.PutOwnerBotInput{
			ID:                 body.ID,
			DefaultDeviceID:    body.DefaultDeviceID,
			UsualSpaceID:       body.UsualSpaceID,
			Name:               body.Name,
			Avatar:             body.Avatar,
			ThreadID:           body.ThreadID,
			Provider:           body.Provider,
			Model:              body.Model,
			Instructions:       body.Instructions,
			PermissionMode:     body.PermissionMode,
			DailyMinutesLimit:  body.DailyMinutesLimit,
			DailyUSDLimitCents: body.DailyUSDLimitCents,
			CardVersion:        body.CardVersion,
			CardJSON:           body.CardJSON,
			CardSignature:      body.CardSignature,
			SignedByDeviceID:   body.SignedByDeviceID,
			CallerDeviceID:     callerDevice,
			RequiresReconfirm:  body.RequiresReconfirm,
			Disabled:           body.Disabled,
			IsLead:             body.IsLead,
			ExpectedRevision:   body.ExpectedRevision,
			Archived:           body.Archived,
		})
		if err != nil {
			writeBotError(w, err, bot)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, bot.ServerID)
		writeJSON(w, http.StatusOK, bot)
	}
}

func ListOwnerBotCardVersions(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		versions, err := database.ListOwnerBotCardVersions(r.Context(), userID, chi.URLParam(r, "botID"))
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
	}
}

func RestoreOwnerBotCardVersion(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		version, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "version")), 10, 64)
		if err != nil || version < 1 {
			writeBotError(w, db.ErrOwnerSyncInvalid, nil)
			return
		}
		var body struct {
			CardJSON         json.RawMessage `json:"card_json"`
			CardSignature    string          `json:"card_signature"`
			SignedByDeviceID string          `json:"signed_by_device_id"`
		}
		if decodeJSONUpTo(w, r, &body, maxBotCardBodyBytes) != nil {
			return
		}
		signerDevice := strings.TrimSpace(body.SignedByDeviceID)
		if signerDevice == "" {
			signerDevice = callerBoundDeviceID(r, database, userID)
		}
		bot, err := database.RestoreOwnerBotCardVersion(r.Context(), userID, chi.URLParam(r, "botID"), version, db.RestoreOwnerBotCardInput{
			CardJSON:         body.CardJSON,
			CardSignature:    body.CardSignature,
			SignedByDeviceID: signerDevice,
		})
		if err != nil {
			writeBotError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, bot.ServerID)
		writeJSON(w, http.StatusOK, bot)
	}
}
