package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const maxVaultRequestBodyBytes = 2 << 20 // 2 MiB for encrypted blobs & recovery bundles

func vaultRequestDeviceID(w http.ResponseWriter, r *http.Request, database *db.Database, userID string) (string, bool) {
	bound, err := database.SessionDevice(r.Context(), userID, currentSessionHash(r))
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return "", false
	}
	headerVals := r.Header.Values(DeviceHeader)
	if len(headerVals) > 1 {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
		return "", false
	}
	claimed := ""
	if len(headerVals) == 1 {
		claimed = strings.ToLower(strings.TrimSpace(headerVals[0]))
	}
	if bound != "" {
		if claimed != "" && claimed != bound {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_mismatch"})
			return "", false
		}
		return bound, true
	}
	if claimed == "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_required"})
		return "", false
	}
	return claimed, true
}

func writeVaultError(w http.ResponseWriter, err error, current any) {
	switch {
	case errors.Is(err, db.ErrVaultInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
	case errors.Is(err, db.ErrDeviceKeyRequired):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_key_required"})
	case errors.Is(err, db.ErrDeviceKeyRevoked):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_key_revoked"})
	case errors.Is(err, db.ErrVaultForbidden):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
	case errors.Is(err, db.ErrVaultNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrVaultConflict):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "revision_conflict",
			"current": current,
		})
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func ListDeviceKeys(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		keys, err := database.ListAccountDeviceKeys(r.Context(), userID)
		if err != nil {
			writeVaultError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"device_keys": keys})
	}
}

func PutDeviceKey(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			DeviceID           string          `json:"device_id"`
			PublicKeyJWK       json.RawMessage `json:"public_key_jwk"`
			KeyFingerprint     string          `json:"key_fingerprint"`
			EnrolledByDeviceID string          `json:"enrolled_by_device_id"`
		}
		if decodeJSONUpTo(w, r, &body, 64<<10) != nil {
			return
		}
		key, err := database.UpsertAccountDeviceKey(r.Context(), userID, db.PutDeviceKeyInput{
			DeviceID:           body.DeviceID,
			PublicKeyJWK:       body.PublicKeyJWK,
			KeyFingerprint:     body.KeyFingerprint,
			EnrolledByDeviceID: body.EnrolledByDeviceID,
		})
		if err != nil {
			writeVaultError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, key)
	}
}

func RevokeDevice(database *db.Database, realtime *RealtimeService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		deviceID := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "deviceID")))
		key, err := database.RevokeAccountDeviceKey(r.Context(), userID, deviceID)
		if err != nil {
			writeVaultError(w, err, nil)
			return
		}
		if realtime != nil {
			realtime.DeviceRemoved(userID, deviceID)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, key)
	}
}

func GetRecoveryBundle(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		bundle, err := database.GetAccountRecoveryBundle(r.Context(), userID)
		if err != nil {
			writeVaultError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, bundle)
	}
}

func PutRecoveryBundle(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Version              int             `json:"version"`
			WrappedKeyCiphertext []byte          `json:"wrapped_key_ciphertext"`
			KDFParams            json.RawMessage `json:"kdf_params"`
		}
		if decodeJSONUpTo(w, r, &body, maxVaultRequestBodyBytes) != nil {
			return
		}
		bundle, err := database.PutAccountRecoveryBundle(r.Context(), userID, db.PutRecoveryBundleInput{
			Version:              body.Version,
			WrappedKeyCiphertext: body.WrappedKeyCiphertext,
			KDFParams:            body.KDFParams,
		})
		if err != nil {
			writeVaultError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, bundle)
	}
}

func ListEncryptedBlobs(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		deviceID, ok := vaultRequestDeviceID(w, r, database, userID)
		if !ok {
			return
		}
		q := r.URL.Query()
		blobs, err := database.ListEncryptedPersonalBlobs(r.Context(), userID, deviceID, db.ListEncryptedBlobsFilter{
			Kind:           strings.TrimSpace(q.Get("kind")),
			ObjectID:       strings.TrimSpace(q.Get("object_id")),
			IncludeDeleted: q.Get("include_deleted") == "1" || q.Get("include_deleted") == "true",
		})
		if err != nil {
			writeVaultError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"blobs": blobs})
	}
}

func GetEncryptedBlob(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		deviceID, ok := vaultRequestDeviceID(w, r, database, userID)
		if !ok {
			return
		}
		blobID := strings.TrimSpace(chi.URLParam(r, "blobID"))
		blob, err := database.GetEncryptedPersonalBlob(r.Context(), userID, deviceID, blobID)
		if err != nil {
			writeVaultError(w, err, nil)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, blob.ServerID)
		writeJSON(w, http.StatusOK, blob)
	}
}

func PutEncryptedBlob(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		deviceID, ok := vaultRequestDeviceID(w, r, database, userID)
		if !ok {
			return
		}
		var body struct {
			ID               string          `json:"id"`
			Kind             string          `json:"kind"`
			ObjectID         string          `json:"object_id"`
			ExpectedRevision int64           `json:"expected_revision"`
			AADMetadata      json.RawMessage `json:"aad_metadata"`
			Ciphertext       []byte          `json:"ciphertext"`
			WrappedKeysJSON  json.RawMessage `json:"wrapped_keys_json"`
		}
		if decodeJSONUpTo(w, r, &body, maxVaultRequestBodyBytes) != nil {
			return
		}
		blob, err := database.PutEncryptedPersonalBlob(r.Context(), userID, deviceID, db.PutEncryptedBlobInput{
			ID:               body.ID,
			Kind:             body.Kind,
			ObjectID:         body.ObjectID,
			ExpectedRevision: body.ExpectedRevision,
			AADMetadata:      body.AADMetadata,
			Ciphertext:       body.Ciphertext,
			WrappedKeysJSON:  body.WrappedKeysJSON,
		})
		if err != nil {
			writeVaultError(w, err, blob)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		setServerIDHeader(w, blob.ServerID)
		writeJSON(w, http.StatusOK, blob)
	}
}

func DeleteEncryptedBlob(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		deviceID, ok := vaultRequestDeviceID(w, r, database, userID)
		if !ok {
			return
		}
		blobID := strings.TrimSpace(r.URL.Query().Get("id"))
		var expectedRev int64
		if rawRev := strings.TrimSpace(r.URL.Query().Get("expected_revision")); rawRev != "" {
			parsed, err := strconv.ParseInt(rawRev, 10, 64)
			if err != nil {
				writeVaultError(w, db.ErrVaultInvalid, nil)
				return
			}
			expectedRev = parsed
		}
		if blobID == "" || expectedRev == 0 {
			var body struct {
				ID               string `json:"id"`
				ExpectedRevision int64  `json:"expected_revision"`
			}
			if r.ContentLength != 0 && decodeJSON(w, r, &body) != nil {
				return
			}
			if blobID == "" {
				blobID = body.ID
			}
			if expectedRev == 0 {
				expectedRev = body.ExpectedRevision
			}
		}
		blob, err := database.DeleteEncryptedPersonalBlob(r.Context(), userID, deviceID, blobID, expectedRev)
		if err != nil {
			writeVaultError(w, err, blob)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, blob)
	}
}
