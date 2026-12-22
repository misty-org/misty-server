package api

import (
	"net/http"
)

const ServerIDHeader = "X-Misty-Server-Id"

func setServerIDHeader(w http.ResponseWriter, serverID string) {
	if serverID != "" {
		w.Header().Set(ServerIDHeader, serverID)
	}
}
