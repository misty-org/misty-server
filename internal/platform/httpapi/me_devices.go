package api

import (
	"crypto/subtle"
	"errors"
	"log"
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
		body := map[string]any{"devices": peers}
		if relay := realtime.IrohRelayURL(); relay != "" {
			body["iroh_relay_url"] = relay
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, body)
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

func IrohRelayAccess(database *db.Database, token string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		given, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !found || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		endpointID := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Iroh-Endpoint-Id")))
		if endpointID == "" {
			endpointID = strings.ToLower(strings.TrimSpace(r.Header.Get("X-Iroh-NodeId")))
		}
		allowed, err := database.RelayEndpointAllowed(r.Context(), endpointID)
		if err != nil {
			log.Printf("relay access check: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if allowed {
			_, _ = w.Write([]byte("true"))
			return
		}
		_, _ = w.Write([]byte("false"))
	}
}
