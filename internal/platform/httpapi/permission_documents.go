package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

// Rules hold the notes of a page and one entry for each place, so they are bigger than most bodies.
const maxPermissionDocumentBytes = 128 << 10

func PermissionDocuments(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		documents, err := database.PermissionDocuments(r.Context(), userID, chi.URLParam(r, "spaceID"))
		answerDocuments(w, map[string]any{"documents": documents}, nil, err)
	}
}

// ChangePermissionDocument is for people only, whatever a document or a role says.
func ChangePermissionDocument(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Revision int64           `json:"revision"`
			Rules    json.RawMessage `json:"rules"`
		}
		if decodeJSONUpTo(w, r, &body, maxPermissionDocumentBytes) != nil {
			return
		}
		document, err := database.ChangePermissionDocument(r.Context(), userID, chi.URLParam(r, "spaceID"), chi.URLParam(r, "page"), body.Revision, body.Rules)
		answerDocuments(w, document, document, err)
	}
}

func OwnPermissionDocuments(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		documents, err := database.OwnPermissionDocumentsForSpace(r.Context(), userID, r.URL.Query().Get("space_id"))
		answerDocuments(w, map[string]any{"documents": documents}, nil, err)
	}
}

func ChangeOwnPermissionDocument(database *db.Database) http.HandlerFunc {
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
		if decodeJSONUpTo(w, r, &body, maxPermissionDocumentBytes) != nil {
			return
		}
		document, err := database.ChangeOwnDocument(r.Context(), userID, chi.URLParam(r, "page"), db.OwnDocumentChange{
			Revision: body.Revision, Rules: body.Rules, Signature: body.Signature, SignedByDeviceID: body.SignedByDeviceID,
		})
		answerDocuments(w, document, document, err)
	}
}

func answerDocuments(w http.ResponseWriter, body any, current *db.PermissionDocument, err error) {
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
