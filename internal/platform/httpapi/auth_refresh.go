package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const RefreshCookieName = "misty_refresh"

const (
	TokenTransportHeader = "X-Misty-Token-Transport"
	AccessTokenHeader    = "X-Misty-Access-Token"
	RefreshTokenHeader   = "X-Misty-Refresh-Token"
	SessionEndedHeader   = "X-Misty-Session-Ended"
)

func usesTokenHeaders(r *http.Request) bool {
	_, hasOrigin := r.Header["Origin"]
	return r.Method == http.MethodPost && !hasOrigin &&
		strings.EqualFold(strings.TrimSpace(r.Header.Get(TokenTransportHeader)), "bearer")
}

func writeTokenHeaders(w http.ResponseWriter, access, refresh string) {
	w.Header().Set(AccessTokenHeader, access)
	w.Header().Set(RefreshTokenHeader, refresh)
	w.Header().Set("Cache-Control", "no-store")
}

func deviceTrustInputFromRequest(r *http.Request) db.DeviceKeyPairInput {
	input, _ := loginDeviceInputFromContext(r)
	if input.DeviceID == "" {
		input.DeviceID = sessionDeviceFor(r)
	} else {
		input.DeviceID = strings.ToLower(strings.TrimSpace(input.DeviceID))
	}
	if strings.TrimSpace(input.Name) == "" {
		input.Name = sessionNameFor(r)
		if name, ok := accounts.NormalizeDeviceName(deviceNameFor(r)); ok {
			input.Name = name
		}
	}
	if strings.TrimSpace(input.Platform) == "" {
		input.Platform = sessionPlatformFor(r)
	} else {
		input.Platform = strings.ToLower(strings.TrimSpace(input.Platform))
	}
	return input
}

func issueSession(w http.ResponseWriter, r *http.Request, database *db.Database, userID string, binding signInBinding) (db.DeviceTrustLoginResult, error) {
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		return db.DeviceTrustLoginResult{}, err
	}
	sid, err := security.GenerateSecureToken()
	if err != nil {
		return db.DeviceTrustLoginResult{}, err
	}
	now := time.Now()
	absolute := now.Add(accounts.SessionAbsoluteTTL)
	expires := sessionRefreshExpiry(now, absolute)
	access, refresh, err := mintSessionPair(signer, userID, sid, binding.jkt, expires)
	if err != nil {
		return db.DeviceTrustLoginResult{}, err
	}
	platform := sessionPlatformFor(r)
	devInput := deviceTrustInputFromRequest(r)
	deviceID := devInput.DeviceID
	if !db.ValidDeviceID(deviceID) {
		deviceID = ""
	}
	session := db.NewSession{SessionHash: security.HashToken(sid), RefreshHash: security.HashToken(refresh), UserID: userID,
		JKT: binding.jkt, Name: sessionNameFor(r), Client: sessionClientFor(r, platform), Platform: platform,
		AppVersion: sessionAppVersionFor(r), DeviceID: deviceID, SecondFactor: binding.secondFactor, Expires: absolute}
	if err := database.CreateBoundSession(r.Context(), session, signInAlerts()); err != nil {
		return db.DeviceTrustLoginResult{}, err
	}
	trust, err := database.EvaluateLoginDeviceTrust(r.Context(), userID, session.SessionHash, devInput)
	if err != nil {
		_, _ = database.EndSession(r.Context(), session.SessionHash)
		return db.DeviceTrustLoginResult{}, err
	}
	if usesTokenHeaders(r) {
		writeTokenHeaders(w, access, refresh)
	} else {
		writeJWTCookies(w, r, access, refresh, expires)
	}
	return trust, nil
}

func mintSessionPair(signer *security.SessionSigner, userID, sid, jkt string, expires time.Time) (string, string, error) {
	accessExpiry := time.Now().Add(security.AccessTokenTTL)
	if expires.Before(accessExpiry) {
		accessExpiry = expires
	}
	access, err := signer.Mint(userID, sid, "access", jkt, accessExpiry)
	if err != nil {
		return "", "", err
	}
	refresh, err := signer.Mint(userID, sid, "refresh", jkt, expires)
	return access, refresh, err
}

func writeJWTCookies(w http.ResponseWriter, r *http.Request, access, refresh string, expires time.Time) {
	ttl := time.Until(expires)
	accessTTL := security.AccessTokenTTL
	if ttl < accessTTL {
		accessTTL = ttl
	}
	writeSessionCookie(w, r, access, accessTTL)
	writeAuthCookie(w, r, RefreshCookieName, refresh, ttl)
	w.Header().Set("Cache-Control", "no-store")
}

func writeAuthCookie(w http.ResponseWriter, r *http.Request, name, value string, ttl time.Duration) {
	secure := IsSecureRequest(r)
	maxAge := int(ttl.Seconds())
	if ttl < 0 {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true,
		Secure: secure, SameSite: SessionCookieSameSite(r, secure), MaxAge: maxAge})
}

func clearAuthCookies(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if usesTokenHeaders(r) {
		w.Header().Set(SessionEndedHeader, "1")
		if !hasAuthCookie(r) {
			return
		}
	}
	writeAuthCookie(w, r, SessionCookieName, "", -time.Second)
	writeAuthCookie(w, r, RefreshCookieName, "", -time.Second)
}

func hasAuthCookie(r *http.Request) bool {
	_, accessErr := r.Cookie(SessionCookieName)
	_, refreshErr := r.Cookie(RefreshCookieName)
	return accessErr == nil || refreshErr == nil
}

func presentedRefreshToken(r *http.Request) (token string, viaHeader, bound, ok bool) {
	if token, scheme, ok := accounts.AuthorizationToken(r); ok {
		return token, true, scheme == security.DPoPScheme, true
	}
	cookie, err := r.Cookie(RefreshCookieName)
	if err != nil {
		return "", false, false, false
	}
	return cookie.Value, false, true, true
}

func refuseRefresh(w http.ResponseWriter, r *http.Request) {
	clearAuthCookies(w, r)
	http.Error(w, "not authenticated", http.StatusUnauthorized)
}

func RefreshSession(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		signer, err := security.SessionSignerFromEnv()
		if err != nil {
			http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
			return
		}
		presented, viaHeader, bound, ok := presentedRefreshToken(r)
		if !ok {
			refuseRefresh(w, r)
			return
		}
		claims, err := signer.Verify(presented, "refresh")
		if err != nil {
			refuseRefresh(w, r)
			return
		}
		if !bound {
			accounts.DPoPChallenge(w.Header(), &security.DPoPError{Code: security.DPoPInvalidProof})
			refuseRefresh(w, r)
			return
		}
		proof, ok := signInProof(w, r)
		if !ok {
			return
		}
		if proof.JKT != claims.JKT() {
			writeProofRefused(w, &security.DPoPError{Code: security.DPoPInvalidProof, Reason: "the proof's key is not the session's"})
			return
		}
		if suspended, err := database.AccountSuspended(r.Context(), claims.Subject); err != nil {
			http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
			return
		} else if suspended {
			clearAuthCookies(w, r)
			writeAccountSuspended(w)
			return
		}
		var access, refresh string
		var expires time.Time
		outcome, err := database.RotateRefreshSession(r.Context(), security.HashToken(claims.SessionID), security.HashToken(presented),
			claims.Subject, proof.JKT, signInAlerts(), func(absolute time.Time) (string, error) {
				expires = sessionRefreshExpiry(time.Now(), absolute)
				var err error
				access, refresh, err = mintSessionPair(signer, claims.Subject, claims.SessionID, proof.JKT, expires)
				return security.HashToken(refresh), err
			})
		if err != nil {
			http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
			return
		}
		switch outcome {
		case db.RefreshRotated:
		case db.RefreshReused, db.RefreshExpired:
			accounts.RevokeSession(security.SessionPublicID(claims.SessionID))
			refuseRefresh(w, r)
			return
		default:
			refuseRefresh(w, r)
			return
		}
		if viaHeader && usesTokenHeaders(r) {
			writeTokenHeaders(w, access, refresh)
		} else {
			writeJWTCookies(w, r, access, refresh, expires)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func CookieCSRFProtection(allowedOrigin func(string) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			_, accessErr := r.Cookie(SessionCookieName)
			_, refreshErr := r.Cookie(RefreshCookieName)
			path := strings.TrimPrefix(r.URL.Path, "/v1")
			if path == "/auth/confirm-email" || path == "/auth/reset-password" || path == "/auth/apple/callback" {
				next.ServeHTTP(w, r)
				return
			}
			login := path == "/login" || path == "/register" ||
				path == "/auth/google" || path == "/auth/google/complete" ||
				path == "/auth/github" || path == "/auth/github/complete" ||
				path == "/auth/apple" || path == "/auth/apple/complete" ||
				path == "/auth/email-code/start" || path == "/auth/email-code/verify" ||
				path == "/setup-keys/redeem" ||
				path == "/auth/confirm-email/sign-in" || path == "/auth/forgot-password"
			if accessErr == nil || refreshErr == nil || login {
				origin := r.Header.Get("Origin")
				if r.Header.Get("X-Misty-CSRF") != "1" || (origin != "" && !allowedOrigin(origin)) {
					http.Error(w, "request origin could not be verified", http.StatusForbidden)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
