package api

import (
	"net/http"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func authenticatedUser(w http.ResponseWriter, r *http.Request, database *db.Database) (string, bool) {
	if rp, ok := RunPassFromContext(r.Context()); ok {
		return rp.OwnerUserID, true
	}
	userID, ok := accounts.AuthenticatedUser(w, r)
	if !ok {
		return "", false
	}
	if !requireConfirmedDevice(w, r, database, userID) {
		return "", false
	}
	return userID, true
}
