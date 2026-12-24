package api

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const sessionDeviceNameHeader = "X-Misty-Device-Name"

// deviceNameFor is the name of the caller's device. Apps percent-encode it, since a header holds only ASCII.
func deviceNameFor(r *http.Request) string {
	sent := r.Header.Get(sessionDeviceNameHeader)
	if name, err := url.PathUnescape(sent); err == nil {
		return name
	}
	return sent
}

func sessionNameFor(r *http.Request) string {
	return accounts.AppSessionName(deviceNameFor(r))
}

func currentSessionHash(r *http.Request) string {
	if sid := accounts.SessionID(r); sid != "" {
		return security.HashToken(sid)
	}
	return ""
}

func ListSessions(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		sessions, err := database.AccountSessions(r.Context(), userID, currentSessionHash(r))
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		for index := range sessions {
			sessions[index].Name = accounts.DisplaySessionName(sessions[index].Name)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
	}
}

func SignOutSession(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		sessionID := chi.URLParam(r, "sessionID")
		ended, err := database.SignOutAccountSession(r.Context(), userID, sessionID)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		if len(ended) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
			return
		}
		revokeEnded(ended)
		if current := currentSessionHash(r); current != "" && security.SessionPublicIDFromHash(current) == sessionID {
			clearAuthCookies(w, r)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func SignOutOtherSessions(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		current := currentSessionHash(r)
		if current == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "not_authenticated"})
			return
		}
		ended, err := database.SignOutOtherSessions(r.Context(), userID, current)
		if err != nil {
			writeSpaceError(w, err)
			return
		}
		revokeEnded(ended)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]int{"signed_out": len(ended)})
	}
}

func StartHostSession(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		claims, err := accounts.VerifiedSession(r)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "not_authenticated"})
			return
		}
		var body struct {
			Proof string `json:"proof"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		proof, err := accounts.CheckProof(r, body.Proof)
		if err != nil {
			if security.DPoPErrorCode(err) == "" {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
				return
			}
			writeProofRefused(w, err)
			return
		}
		if proof.JKT == claims.JKT() {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "host_key_required"})
			return
		}
		signer, err := security.SessionSignerFromEnv()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		sid, err := security.GenerateSecureToken()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		now := time.Now()
		absolute := now.Add(accounts.SessionAbsoluteTTL)
		expires := sessionRefreshExpiry(now, absolute)
		access, refresh, err := mintSessionPair(signer, userID, sid, proof.JKT, expires)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		err = database.CreateHostSession(r.Context(), security.HashToken(claims.SessionID), db.NewSession{
			SessionHash: security.HashToken(sid), RefreshHash: security.HashToken(refresh), UserID: userID, JKT: proof.JKT,
			Name: sessionNameFor(r), Client: db.SessionClientHost, AppVersion: sessionAppVersionFor(r), Expires: absolute})
		if errors.Is(err, db.ErrSessionNotFound) {
			writeJSON(w, http.StatusConflict, map[string]string{"code": "host_session_refused"})
			return
		}
		if err != nil {
			log.Printf("host session for %s: %v", userID, err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]any{
			"session_id":    security.SessionPublicID(sid),
			"access_token":  access,
			"refresh_token": refresh,
			"expires_in":    int(security.AccessTokenTTL.Seconds()),
		})
	}
}

func RoomTicket(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, database)
		if !ok {
			return
		}
		claims, err := accounts.VerifiedSession(r)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "not_authenticated"})
			return
		}
		signer, err := security.SessionSignerFromEnv()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		ticket, err := signer.Mint(userID, security.SessionPublicID(claims.SessionID), "room", claims.JKT(), time.Now().Add(security.RoomTicketTTL))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, map[string]any{"ticket": ticket, "expires_in": int(security.RoomTicketTTL.Seconds())})
	}
}
