package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func writeDeviceTrustError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrConfirmationNotFound), errors.Is(err, db.ErrRecoveryNotFound), errors.Is(err, db.ErrDeviceNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrConfirmationExpired):
		writeJSON(w, http.StatusGone, map[string]string{"code": "confirmation_expired"})
	case errors.Is(err, db.ErrConfirmationLocked):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "confirmation_locked"})
	case errors.Is(err, db.ErrConfirmationInvalidCode):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "wrong_code"})
	case errors.Is(err, db.ErrInvalidSignedRecord):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_signed_record"})
	case errors.Is(err, db.ErrDeviceRevoked):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_revoked"})
	case errors.Is(err, db.ErrDeviceMismatch):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "device_mismatch", "message": "Another sign-in on this device is still in use. Sign that one out, or remove this device from your account, then sign in again."})
	case errors.Is(err, db.ErrRecoveryNotReady):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "recovery_not_ready"})
	case errors.Is(err, db.ErrRecoveryConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "recovery_already_waiting"})
	case errors.Is(err, db.ErrInvalidBackupCode):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_backup_code"})
	default:
		writeSpaceError(w, err)
	}
}

// registerConfirmedDeviceKeys keeps the two keys of a device that is already confirmed, which has none
// until it says so. Keys that are already kept never change this way.
func registerConfirmedDeviceKeys(r *http.Request, database *db.Database, userID string, input db.DeviceKeyPairInput) (bool, error) {
	sessionHash := currentSessionHash(r)
	confirmed, err := database.SessionDeviceConfirmed(r.Context(), userID, sessionHash)
	if err != nil || !confirmed {
		return false, err
	}
	_, err = database.HelloAccountDevice(r.Context(), userID, security.SessionPublicIDFromHash(sessionHash), db.AccountDevice{
		ID:             strings.ToLower(strings.TrimSpace(input.DeviceID)),
		Name:           strings.TrimSpace(input.Name),
		Platform:       strings.ToLower(strings.TrimSpace(input.Platform)),
		UserPresentJKT: input.UserPresentJKT,
		UserPresentJWK: input.UserPresentJWK,
		BackgroundJKT:  input.BackgroundJKT,
		BackgroundJWK:  input.BackgroundJWK,
	})
	return err == nil, err
}

func GetCurrentDeviceConfirmation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodPost {
			var raw struct {
				DeviceID       string          `json:"device_id"`
				TargetDeviceID string          `json:"target_device_id"`
				Name           string          `json:"name"`
				TargetName     string          `json:"target_name"`
				Platform       string          `json:"platform"`
				TargetPlatform string          `json:"target_platform"`
				UserPresentJKT string          `json:"user_present_jkt"`
				UserPresentJWK json.RawMessage `json:"user_present_jwk"`
				BackgroundJKT  string          `json:"background_jkt"`
				BackgroundJWK  json.RawMessage `json:"background_jwk"`
			}
			if decodeJSON(w, r, &raw) != nil {
				return
			}
			body := db.DeviceKeyPairInput{
				DeviceID:       firstNonEmpty(raw.DeviceID, raw.TargetDeviceID),
				Name:           firstNonEmpty(raw.Name, raw.TargetName),
				Platform:       firstNonEmpty(raw.Platform, raw.TargetPlatform),
				UserPresentJKT: raw.UserPresentJKT,
				UserPresentJWK: raw.UserPresentJWK,
				BackgroundJKT:  raw.BackgroundJKT,
				BackgroundJWK:  raw.BackgroundJWK,
			}
			registered, err := registerConfirmedDeviceKeys(r, database, userID, body)
			if err != nil {
				writeDeviceTrustError(w, err)
				return
			}
			if registered {
				writeJSON(w, http.StatusOK, map[string]any{"confirmed": true, "confirmation": nil, "user_id": userID})
				return
			}
			conf, shortCode, err := database.CreateDeviceConfirmation(r.Context(), userID, currentSessionHash(r), body)
			if err != nil {
				writeDeviceTrustError(w, err)
				return
			}
			writeJSON(w, http.StatusCreated, map[string]any{
				"confirmed":    false,
				"confirmation": conf,
				"short_code":   shortCode,
				"user_id":      userID,
			})
			return
		}
		conf, confirmed, err := database.CurrentDeviceConfirmation(r.Context(), userID, currentSessionHash(r))
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"confirmed":    confirmed,
			"confirmation": conf,
			"user_id":      userID,
		})
	}
}

func ListDeviceConfirmations(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListDeviceConfirmations(r.Context(), userID)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"confirmations": items})
	}
}

func ApproveDeviceConfirmation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		confirmerDeviceID, ok := sessionDevice(w, r, database, userID)
		if !ok {
			return
		}
		confirmationID := strings.TrimSpace(chi.URLParam(r, "confirmationID"))
		var body struct {
			ShortCode  string `json:"short_code"`
			SignedNote string `json:"signed_note"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		conf, device, err := database.ConfirmDevice(r.Context(), userID, confirmerDeviceID, confirmationID, body.ShortCode, body.SignedNote)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"confirmation": conf,
			"device":       device,
		})
	}
}

func RefuseDeviceConfirmation(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		actorDeviceID, ok := sessionDevice(w, r, database, userID)
		if !ok {
			return
		}
		confirmationID := strings.TrimSpace(chi.URLParam(r, "confirmationID"))
		conf, ended, err := database.RefuseDeviceConfirmation(r.Context(), userID, actorDeviceID, confirmationID)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		revokeEnded(ended)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"confirmation": conf})
	}
}

func ListDeviceRevocations(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListDeviceRevocations(r.Context(), userID)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"revocations": items})
	}
}

func StopAllBots(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		ctrl, err := database.StopAllBots(r.Context(), userID)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, ctrl)
	}
}

func GetBotControls(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		ctrl, err := database.GetAccountBotControls(r.Context(), userID)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, ctrl)
	}
}

func UpdateBotControls(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			BotToBotEnabled         *bool `json:"bot_to_bot_enabled"`
			GlobalDailyMinutesLimit *int  `json:"global_daily_minutes_limit"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		ctrl, err := database.UpdateAccountBotControls(r.Context(), userID, body.BotToBotEnabled, body.GlobalDailyMinutesLimit)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, ctrl)
	}
}

func StartAccountRecovery(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			BackupCode     string          `json:"backup_code"`
			DeviceID       string          `json:"device_id"`
			Name           string          `json:"name"`
			Platform       string          `json:"platform"`
			UserPresentJKT string          `json:"user_present_jkt"`
			UserPresentJWK json.RawMessage `json:"user_present_jwk"`
			BackgroundJKT  string          `json:"background_jkt"`
			BackgroundJWK  json.RawMessage `json:"background_jwk"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		req, err := database.StartLastDeviceRecovery(r.Context(), userID, body.BackupCode, db.DeviceKeyPairInput{
			DeviceID:       body.DeviceID,
			Name:           body.Name,
			Platform:       body.Platform,
			UserPresentJKT: body.UserPresentJKT,
			UserPresentJWK: body.UserPresentJWK,
			BackgroundJKT:  body.BackgroundJKT,
			BackgroundJWK:  body.BackgroundJWK,
		})
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]any{"recovery": req})
	}
}

func ListAccountRecoveries(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		items, err := database.ListAccountRecoveries(r.Context(), userID)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"recoveries": items})
	}
}

func CompleteAccountRecovery(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		recoveryID := strings.TrimSpace(chi.URLParam(r, "recoveryID"))
		req, device, err := database.CompleteLastDeviceRecovery(r.Context(), userID, recoveryID)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"recovery": req,
			"device":   device,
		})
	}
}

func CancelAccountRecovery(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		recoveryID := strings.TrimSpace(chi.URLParam(r, "recoveryID"))
		req, err := database.CancelLastDeviceRecovery(r.Context(), userID, recoveryID)
		if err != nil {
			writeDeviceTrustError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"recovery": req})
	}
}
