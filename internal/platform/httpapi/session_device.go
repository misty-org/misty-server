package api

import (
	"log"
	"net/http"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func sessionDeviceFor(r *http.Request) string {
	device := strings.ToLower(strings.TrimSpace(r.Header.Get(DeviceHeader)))
	if !db.ValidDeviceID(device) {
		return ""
	}
	return device
}

func requireDevice(w http.ResponseWriter, r *http.Request, database *db.Database, userID string) bool {
	_, ok := sessionDevice(w, r, database, userID)
	return ok
}

func sessionDevice(w http.ResponseWriter, r *http.Request, database *db.Database, userID string) (string, bool) {
	if database == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
		return "", false
	}
	if rp, isRun := RunPassFromContext(r.Context()); isRun {
		return rp.DeviceID, true
	}
	device, err := database.SessionDevice(r.Context(), userID, currentSessionHash(r))
	if err != nil {
		log.Printf("Reading the device of a session for user %s failed: %v", userID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
		return "", false
	}
	if device == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_required"})
		return "", false
	}
	if claimed := r.Header.Values(DeviceHeader); len(claimed) > 1 ||
		(len(claimed) == 1 && strings.ToLower(strings.TrimSpace(claimed[0])) != device) {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
		return "", false
	}
	return device, true
}
