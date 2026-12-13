package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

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

func RemoveDevice(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		deviceID := strings.ToLower(chi.URLParam(r, "deviceID"))
		removed, err := database.RemoveAccountDevice(r.Context(), userID, deviceID)
		if errors.Is(err, db.ErrDeviceNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		realtime.DeviceRemoved(userID, deviceID)
		if current := currentSessionHash(r); removed.SignedOut && current != "" && security.SessionPublicIDFromHash(current) == removed.SessionID {
			clearAuthCookies(w, r)
		}
		w.WriteHeader(http.StatusNoContent)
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
