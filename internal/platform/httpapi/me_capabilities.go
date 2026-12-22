package api

import (
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const ServerIDHeader = "X-Misty-Server-Id"

var defaultServerCapabilities = []string{
	"owner_sync",
	"encrypted_personal_vault",
	"device_keys",
	"recovery_bundle",
	"owner_runs",
	"owner_bots",
}

func setServerIDHeader(w http.ResponseWriter, serverID string) {
	if serverID != "" {
		w.Header().Set(ServerIDHeader, serverID)
	}
}

func GetCapabilities(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := authenticatedUser(w, r, database); !ok {
			return
		}
		serverID, err := database.GetOrInitServerID(r.Context())
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, serverID)
		writeJSON(w, http.StatusOK, map[string]any{
			"server_id":    serverID,
			"capabilities": defaultServerCapabilities,
		})
	}
}
