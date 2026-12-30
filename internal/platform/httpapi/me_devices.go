package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const maxDeviceCapabilitiesBodyBytes = 16 << 10

func ListDevices(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		peers, err := realtime.DevicePeers(r.Context(), userID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"devices": peers})
	}
}

func DeleteAccountDevice(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return RemoveDevice(database, realtime)
}

func RemoveDevice(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Password              string `json:"password"`
			ReauthenticationToken string `json:"reauthentication_token"`
			SignedNote            string `json:"signed_note"`
		}
		if err := decodeOptionalJSON(w, r, &body, maxJSONBodyBytes); err != nil {
			return
		}
		valid, err := database.VerifyAccountReauthentication(r.Context(), userID, body.Password, body.ReauthenticationToken)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if !valid {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "account_reauthentication_failed"})
			return
		}
		deviceID := strings.ToLower(chi.URLParam(r, "deviceID"))
		actorDeviceID, err := database.SessionDevice(r.Context(), userID, currentSessionHash(r))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		removed, err := database.RemoveDevice(r.Context(), userID, actorDeviceID, deviceID, body.SignedNote)
		switch {
		case errors.Is(err, db.ErrDeviceNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		case errors.Is(err, db.ErrInvalidSignedRecord):
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_signed_record"})
			return
		case err != nil:
			writeSpaceError(w, err)
			return
		}
		revokeEnded(removed.EndedSessions)
		realtime.DeviceRemoved(userID, deviceID)
		if current := currentSessionHash(r); removed.SignedOut && current != "" && security.SessionPublicIDFromHash(current) == removed.SessionID {
			clearAuthCookies(w, r)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, removed)
	}
}

func UpdateAccountDeviceCapabilities(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		deviceID := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "deviceID")))
		boundDevice, ok := sessionDevice(w, r, database, userID)
		if !ok {
			return
		}
		if boundDevice != deviceID {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
			return
		}
		var caps db.DeviceCapabilities
		if decodeJSONUpTo(w, r, &caps, maxDeviceCapabilitiesBodyBytes) != nil {
			return
		}
		updated, err := database.UpdateAccountDeviceCapabilities(r.Context(), userID, deviceID, caps)
		switch {
		case errors.Is(err, db.ErrDeviceNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		case err != nil:
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, updated)
	}
}

func MakeMainDevice(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		device, err := database.SetMainAccountDevice(r.Context(), userID, strings.ToLower(chi.URLParam(r, "deviceID")))
		switch {
		case errors.Is(err, db.ErrDeviceNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		case errors.Is(err, db.ErrSpaceInvalid):
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "not_a_computer"})
			return
		case err != nil:
			writeSpaceError(w, err)
			return
		}
		realtime.MainDeviceChanged(userID, device.ID)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, device)
	}
}

func RenameDevice(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		if err := decodeJSON(w, r, &body); err != nil {
			return
		}
		device, err := database.RenameAccountDevice(r.Context(), userID, strings.ToLower(chi.URLParam(r, "deviceID")), body.Name)
		switch {
		case errors.Is(err, db.ErrDeviceNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		case errors.Is(err, db.ErrSpaceInvalid):
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_name"})
			return
		case err != nil:
			writeSpaceError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, device)
	}
}
