package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path"
	"strings"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/transport"
)

const maxJSONBodyBytes = 8 << 10

var errInvalidJSON = errors.New("invalid json request body")

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	return decodeJSONUpTo(w, r, dst, maxJSONBodyBytes)
}

func decodeJSONUpTo(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)

	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(dst); err != nil {
		return rejectInvalidJSON(w)
	}

	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return rejectInvalidJSON(w)
	}

	return nil
}

func rejectInvalidJSON(w http.ResponseWriter) error {
	writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request"})
	return errInvalidJSON
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	transport.WriteJSON(w, status, payload)
}

// normalizeRoutePath turns a request's path into the route it is about, without the version in front.
func normalizeRoutePath(rawPath string) string {
	p := strings.ToLower(path.Clean("/" + strings.TrimSpace(rawPath)))
	for _, prefix := range []string{"/api/v1", "/v1"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok && (rest == "" || rest[0] == '/') {
			return path.Clean("/" + rest)
		}
	}
	return p
}

func IsAllowedUnconfirmedPath(rawPath string) bool {
	p := normalizeRoutePath(rawPath)
	switch {
	case p == "/logout",
		p == "/auth/refresh",
		p == "/me/device-confirmations/current",
		p == "/me/recovery",
		strings.HasPrefix(p, "/me/recovery/"):
		return true
	default:
		return false
	}
}

// deviceConfirmedKey marks a request whose device was already checked, with the person it is for.
type deviceConfirmedKey struct{}

func requireConfirmedDevice(w http.ResponseWriter, r *http.Request, database *db.Database, userID string) bool {
	if checked, _ := r.Context().Value(deviceConfirmedKey{}).(string); checked != "" && checked == userID {
		return true
	}
	if database == nil || database.Conn == nil || IsAllowedUnconfirmedPath(r.URL.Path) {
		return true
	}
	sessionHash := currentSessionHash(r)
	if sessionHash == "" {
		return true
	}
	confirmed, err := database.SessionDeviceConfirmed(r.Context(), userID, sessionHash)
	if err != nil {
		log.Printf("Checking device confirmation for user %s failed: %v", userID, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
		return false
	}
	if !confirmed {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "device_confirmation_required"})
		return false
	}
	return true
}

func RequireConfirmedDeviceMiddleware(database *db.Database) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if IsAllowedUnconfirmedPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			userID, err := accounts.SessionUserID(r)
			if err == nil && userID != "" {
				if !requireConfirmedDevice(w, r, database, userID) {
					return
				}
				r = r.WithContext(context.WithValue(r.Context(), deviceConfirmedKey{}, userID))
			}
			next.ServeHTTP(w, r)
		})
	}
}
