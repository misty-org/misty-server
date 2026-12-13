package api

import (
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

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

type pushActivityRequest struct {
	Environment string `json:"environment"`
	Token       string `json:"token"`
}

type pushFilterRequest struct {
	Spaces string   `json:"spaces"`
	Muted  []string `json:"muted"`
}

func pushSession(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	userID, ok := authenticatedUser(w, r, nil)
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
		userID, session, ok := pushSession(w, r)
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
		case db.PushKindAPNs, db.PushKindAPNsStart:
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

func SetPushActivity(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, session, ok := pushSession(w, r)
		if !ok {
			return
		}
		var body pushActivityRequest
		if decodeJSONUpTo(w, r, &body, maxPushBodyBytes) != nil {
			return
		}
		target := db.PushTarget{Kind: db.PushKindAPNsActivity, Environment: body.Environment, Token: body.Token,
			ThreadID: chi.URLParam(r, "threadID")}
		if err := database.SetPushTarget(r.Context(), userID, session, target); err != nil {
			writePushError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func RemovePushActivity(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, session, ok := pushSession(w, r)
		if !ok {
			return
		}
		if err := database.RemovePushActivity(r.Context(), userID, session, chi.URLParam(r, "threadID")); err != nil {
			writePushError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func SetPushFilter(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, session, ok := pushSession(w, r)
		if !ok {
			return
		}
		var body pushFilterRequest
		if decodeJSONUpTo(w, r, &body, maxPushBodyBytes) != nil {
			return
		}
		if err := database.SetPushFilter(r.Context(), userID, session, db.PushFilter{Spaces: body.Spaces, Muted: body.Muted}); err != nil {
			writePushError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func RemovePushTargets(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, session, ok := pushSession(w, r)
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

func PushVAPIDKey() http.HandlerFunc {
	public := ""
	if cfg, err := push.ConfigFromEnv(); err == nil && cfg.VAPID != nil {
		public, _ = push.VAPIDPublicKey(cfg.VAPID)
	}
	return func(w http.ResponseWriter, _ *http.Request) {
		if public == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "push_unavailable"})
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=3600")
		writeJSON(w, http.StatusOK, map[string]string{"key": public})
	}
}
