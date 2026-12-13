package api

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/email"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	sessionPlatformHeader   = "X-Misty-Platform"
	sessionAppVersionHeader = "X-Misty-App-Version"
)

var sessionAppVersionPattern = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,32}$`)

type signInBinding struct {
	jkt          string
	secondFactor bool
}

func signInProof(w http.ResponseWriter, r *http.Request) (security.DPoPProof, bool) {
	proof, err := accounts.RequestProof(r)
	switch {
	case err == nil:
		return proof, true
	case errors.Is(err, accounts.ErrProofMissing):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "dpop_required"})
	case security.DPoPErrorCode(err) != "":
		writeProofRefused(w, err)
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error"})
	}
	return security.DPoPProof{}, false
}

func writeProofRefused(w http.ResponseWriter, err error) {
	accounts.DPoPChallenge(w.Header(), err)
	code := security.DPoPErrorCode(err)
	if code == "" {
		code = security.DPoPInvalidProof
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{"code": code})
}

func sessionPlatformFor(r *http.Request) string {
	platform := strings.ToLower(strings.TrimSpace(r.Header.Get(sessionPlatformHeader)))
	if platform == "darwin" {
		platform = "macos"
	}
	if !db.ValidSessionPlatform(platform) {
		platform = ""
	}
	if platform == "" && !usesTokenHeaders(r) {
		platform = "web"
	}
	return platform
}

func sessionClientFor(r *http.Request, platform string) string {
	if !usesTokenHeaders(r) {
		return db.SessionClientWeb
	}
	if platform == "ios" || platform == "android" {
		return db.SessionClientPhone
	}
	return db.SessionClientDesktop
}

func sessionAppVersionFor(r *http.Request) string {
	version := strings.TrimSpace(r.Header.Get(sessionAppVersionHeader))
	if !sessionAppVersionPattern.MatchString(version) {
		return ""
	}
	return version
}

func signInAlerts() db.SignInAlerts {
	return db.SignInAlerts{Email: email.Configured()}
}

func sessionRefreshExpiry(now, absolute time.Time) time.Time {
	idle := now.Add(accounts.SessionIdleTTL)
	if absolute.Before(idle) {
		return absolute
	}
	return idle
}

func revokeEnded(ended []string) {
	for _, id := range ended {
		accounts.RevokeSession(id)
	}
}
