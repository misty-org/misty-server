package api

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func writeDevicePairingError(w http.ResponseWriter, err error) {
	var decided *db.PairingAlreadyDecidedError
	switch {
	case errors.As(err, &decided):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":     "already_decided",
			"decision": decided.Decision,
		})
	case errors.Is(err, db.ErrPairingClaimPending):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":    "claim_pending",
			"message": "A phone is already waiting for your approval in another window or device.",
		})
	case errors.Is(err, db.ErrPairingOfferExpired):
		writeJSON(w, http.StatusGone, map[string]string{
			"code":    "pairing_expired",
			"message": "This pairing request expired.",
		})
	case errors.Is(err, db.ErrPairingOfferNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
	case errors.Is(err, db.ErrInvalidSignedRecord),
		errors.Is(err, db.ErrDeviceRevoked),
		errors.Is(err, db.ErrDeviceMismatch):
		writeDeviceTrustError(w, err)
	default:
		writeSpaceError(w, err)
	}
}

func StartDevicePairingOffer(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		issuerDeviceID := sessionDeviceFor(r)
		if issuerDeviceID == "" {
			issuerDeviceID, _ = database.SessionDevice(r.Context(), userID, currentSessionHash(r))
		}
		offer, err := database.CreateDevicePairingOffer(r.Context(), userID, issuerDeviceID)
		if err != nil {
			if errors.Is(err, db.ErrPairingOfferExhausted) {
				log.Printf("device pairing start: %v", err)
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "unavailable"})
				return
			}
			writeDevicePairingError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, offer)
	}
}

func GetDevicePairingOffer(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		offerID := strings.TrimSpace(chi.URLParam(r, "offerID"))
		status, err := database.GetDevicePairingOffer(r.Context(), userID, offerID)
		if err != nil {
			writeDevicePairingError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, status)
	}
}

func ApproveDevicePairingOffer(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		offerID := strings.TrimSpace(chi.URLParam(r, "offerID"))
		var body struct {
			SignedNote string `json:"signed_note"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		signedNote := strings.TrimSpace(body.SignedNote)
		confirmerDeviceID := ""
		if signedNote != "" {
			var hasDevice bool
			confirmerDeviceID, hasDevice = sessionDevice(w, r, database, userID)
			if !hasDevice {
				return
			}
		}
		confirmed, err := database.ApproveDevicePairingOffer(r.Context(), userID, confirmerDeviceID, offerID, signedNote)
		if err != nil {
			writeDevicePairingError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"state":     db.DevicePairingApproved,
			"confirmed": confirmed,
		})
	}
}

func RefuseDevicePairingOffer(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		offerID := strings.TrimSpace(chi.URLParam(r, "offerID"))
		if err := database.RefuseDevicePairingOffer(r.Context(), userID, offerID); err != nil {
			writeDevicePairingError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"state": db.DevicePairingRefused,
		})
	}
}
