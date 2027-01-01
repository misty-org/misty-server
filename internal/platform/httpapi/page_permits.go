package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// Rules hold the notes of a page and one entry for each place, so they are bigger than most bodies.
const maxPermitBytes = 128 << 10

func PagePermits(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		permits, err := database.PagePermits(r.Context(), userID, chi.URLParam(r, "spaceID"))
		answerPermits(w, map[string]any{"documents": permits}, nil, err)
	}
}

// ChangePagePermit is for people only, whatever a permit or a role says.
func ChangePagePermit(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Revision int64           `json:"revision"`
			Rules    json.RawMessage `json:"rules"`
		}
		if decodeJSONUpTo(w, r, &body, maxPermitBytes) != nil {
			return
		}
		permit, err := database.ChangePagePermit(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "page"), body.Revision, body.Rules)
		answerPermits(w, permit, permit, err)
	}
}

func OwnPermits(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		permits, err := database.OwnPermitsForSpace(r.Context(), userID, r.URL.Query().Get("space_id"))
		answerPermits(w, map[string]any{"documents": permits}, nil, err)
	}
}

func ChangeOwnPermit(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Revision         int64           `json:"revision"`
			Rules            json.RawMessage `json:"rules"`
			Signature        string          `json:"signature"`
			SignedByDeviceID string          `json:"signed_by_device_id"`
		}
		if decodeJSONUpTo(w, r, &body, maxPermitBytes) != nil {
			return
		}
		permit, err := database.ChangeOwnPermit(r.Context(), userID, chi.URLParam(r, "page"), db.OwnPermitChange{
			Revision: body.Revision, Rules: body.Rules, Signature: body.Signature, SignedByDeviceID: body.SignedByDeviceID,
		})
		answerPermits(w, permit, permit, err)
	}
}

func answerPermits(w http.ResponseWriter, body any, current *db.PagePermit, err error) {
	switch {
	case err == nil:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, body)
	case errors.Is(err, db.ErrOwnerSyncConflict):
		writeOwnerSyncError(w, err, current)
	case errors.Is(err, db.ErrSpaceForbidden), errors.Is(err, db.ErrSpaceNotFound):
		writeSpaceError(w, err)
	default:
		writeBotError(w, err, nil)
	}
}
