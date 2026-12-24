package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/push"
)

const maxPushBodyBytes = 64 << 10

type pushTargetRequest struct {
	Kind        string `json:"kind"`
	Environment string `json:"environment"`
	Token       string `json:"token"`
	Endpoint    string `json:"endpoint"`
	P256DH      string `json:"p256dh"`
	Auth        string `json:"auth"`
}

type pushFilterRequest struct {
	Spaces   string   `json:"spaces"`
	Muted    []string `json:"muted"`
	Agents   string   `json:"agents"`
	Tasks    string   `json:"tasks"`
	Due      string   `json:"due"`
	Timezone string   `json:"timezone"`
}

func pushSession(w http.ResponseWriter, r *http.Request, database *db.Database) (string, string, bool) {
	userID, ok := authenticatedUser(w, r, database)
	if !ok {
		return "", "", false
	}
	session := currentSessionHash(r)
	if session == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "not_authenticated"})
		return "", "", false
	}
	return userID, session, true
}

func writePushError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrSessionNotFound):
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "not_authenticated"})
	case errors.Is(err, db.ErrNotPhoneSession):
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "phone_session_required"})
	case errors.Is(err, db.ErrPushTargetInvalid), errors.Is(err, push.ErrEndpointRefused):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_push_target"})
	default:
		log.Printf("push targets: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
	}
}

func SetPushTarget(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, session, ok := pushSession(w, r, database)
		if !ok {
			return
		}
		var body pushTargetRequest
		if decodeJSONUpTo(w, r, &body, maxPushBodyBytes) != nil {
			return
		}
		target := db.PushTarget{Kind: body.Kind, Environment: body.Environment, Token: body.Token, Endpoint: body.Endpoint,
			P256DH: body.P256DH, Auth: body.Auth}
		switch body.Kind {
		case db.PushKindWebPush:
			if _, err := push.CheckEndpoint(body.Endpoint); err != nil {
				writePushError(w, err)
				return
			}
			if err := push.CheckSubscriptionKeys(body.P256DH, body.Auth); err != nil {
				writePushError(w, err)
				return
			}
		case db.PushKindAPNs:
		default:
			writePushError(w, db.ErrPushTargetInvalid)
			return
		}
		if err := database.SetPushTarget(r.Context(), userID, session, target); err != nil {
			writePushError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func SetPushFilter(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, session, ok := pushSession(w, r, database)
		if !ok {
			return
		}
		var body pushFilterRequest
		if decodeJSONUpTo(w, r, &body, maxPushBodyBytes) != nil {
			return
		}
		if err := database.SetPushFilter(r.Context(), userID, session, db.PushFilter(body)); err != nil {
			writePushError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func RemovePushTargets(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, session, ok := pushSession(w, r, database)
		if !ok {
			return
		}
		if err := database.RemovePushTargets(r.Context(), userID, session); err != nil {
			writePushError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// PushKey answers the key an Android phone subscribes with, so only this server can send to it.
func PushKey(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := pushSession(w, r, database); !ok {
			return
		}
		cfg, err := push.ConfigFromEnv()
		if err != nil || cfg.VAPID == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"code": "push_unavailable"})
			return
		}
		key, err := push.VAPIDPublicKey(cfg.VAPID)
		if err != nil {
			writePushError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"key": key})
	}
}

// SeePush is sent as Misty opens on a phone.
func SeePush(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, session, ok := pushSession(w, r, database)
		if !ok {
			return
		}
		if err := database.SeePush(r.Context(), userID, session); err != nil {
			writePushError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
