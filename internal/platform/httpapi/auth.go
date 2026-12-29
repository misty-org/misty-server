package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"golang.org/x/crypto/bcrypt"
)

type loginDeviceContextKey struct{}

func withLoginDeviceInput(r *http.Request, input db.DeviceKeyPairInput) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), loginDeviceContextKey{}, input))
}

func loginDeviceInputFromContext(r *http.Request) (db.DeviceKeyPairInput, bool) {
	v, ok := r.Context().Value(loginDeviceContextKey{}).(db.DeviceKeyPairInput)
	return v, ok
}

func Register(database *db.Database) http.HandlerFunc {
	return RegisterWithGoogle(database, nil)
}

func RegisterWithGoogle(database *db.Database, googleSignIn *GoogleSignInService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name     string `json:"name"`
			Username string `json:"username"`
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if body.Username == "" || body.Email == "" || body.Password == "" {
			http.Error(w, "username, email, and password required", http.StatusBadRequest)
			return
		}
		body.Email = strings.TrimSpace(body.Email)
		if body.Email == "" {
			http.Error(w, "email and password required", http.StatusBadRequest)
			return
		}
		if err := accounts.ValidateNewPassword(body.Password); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := checkNewPasswordBreached(r.Context(), body.Password); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		existing, _, err := database.GetUserByEmail(body.Email)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if existing != nil && existing.Provider != "misty" {
			writeUseGoogle(w)
			return
		}
		if existing != nil {
			http.Error(w, "email already registered", http.StatusConflict)
			return
		}
		googleEnabled := googleSignInConfigured()
		if googleSignIn != nil {
			googleEnabled = googleSignIn.Enabled()
		}
		if googleEnabled && db.IsServerOwnerEmail(body.Email) {
			writeOwnerUsesGoogle(w)
			return
		}
		if allowed, err := registrationAllowed(r.Context(), database, body.Email); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		} else if !allowed {
			writeRegistrationClosed(w)
			return
		}
		anyAccount, err := database.AnyAccount(r.Context())
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if anyAccount && confirmsEmail() {
			holdForConfirmation(w, r, database, db.PendingAccount{Username: body.Username, Email: body.Email, Password: body.Password})
			return
		}
		hold := anyAccount && openSignup()

		user, err := database.CreateUserWithUsername(body.Username, body.Email, body.Password)
		if err != nil {
			if errors.Is(err, db.ErrEmailTaken) {
				http.Error(w, "email already registered", http.StatusConflict)
				return
			}
			if errors.Is(err, db.ErrInvalidUsername) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if errors.Is(err, db.ErrUsernameTaken) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			http.Error(w, "failed to create user", http.StatusInternalServerError)
			return
		}
		if hold {
			if err := openSignupLimits(r.Context(), database, user.ID); err != nil {
				http.Error(w, "failed to create user", http.StatusInternalServerError)
				return
			}
		}

		writeAuthSession(w, r, database, user, http.StatusCreated)
	}
}

func writeOwnerUsesGoogle(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]string{"code": "use_google", "message": "This server's owner signs in with Google. Please use Continue with Google instead."})
}

func writeUseGoogle(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]string{"code": "use_google", "message": "This email already exists as a Misty account. Please use Continue with Google instead."})
}

func Login(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Email          string          `json:"email"`
			Password       string          `json:"password"`
			Waiting        bool            `json:"waiting"`
			DeviceID       string          `json:"device_id"`
			DeviceName     string          `json:"device_name"`
			Platform       string          `json:"platform"`
			UserPresentJKT string          `json:"user_present_jkt"`
			UserPresentJWK json.RawMessage `json:"user_present_jwk"`
			BackgroundJKT  string          `json:"background_jkt"`
			BackgroundJWK  json.RawMessage `json:"background_jwk"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		body.Email = strings.TrimSpace(body.Email)
		if body.Email == "" || body.Password == "" {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		failures := passwordFailureCaps(r, body.Email)
		if lockedOut(w, r, database, failures, "too many sign-in attempts; try again later") {
			return
		}

		user, hash, err := database.GetUserByEmail(body.Email)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if user == nil && pendingSignIn(w, r, database, body.Email, body.Password, body.Waiting) {
			return
		}
		if user != nil && user.Provider != "misty" {
			writeUseGoogle(w)
			return
		}
		if user == nil {
			recordFailure(r, database, failures)
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(body.Password)) != nil {
			recordFailure(r, database, failures)
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
		clearFailures(r, database, failures)
		database.UpgradePasswordHash(user.ID, hash, body.Password)

		if body.Waiting {
			writeJSON(w, http.StatusOK, map[string]string{"status": "confirmed"})
			return
		}
		if body.DeviceID != "" || body.UserPresentJKT != "" || len(body.UserPresentJWK) > 0 || body.BackgroundJKT != "" {
			r = withLoginDeviceInput(r, db.DeviceKeyPairInput{
				DeviceID:       body.DeviceID,
				Name:           body.DeviceName,
				Platform:       body.Platform,
				UserPresentJKT: body.UserPresentJKT,
				UserPresentJWK: body.UserPresentJWK,
				BackgroundJKT:  body.BackgroundJKT,
				BackgroundJWK:  body.BackgroundJWK,
			})
		}
		writeAuthSession(w, r, database, user, http.StatusOK)
	}
}

var unknownAccountHash = sync.OnceValue(func() []byte {
	secret, _ := security.GenerateSecureToken()
	hash, err := bcrypt.GenerateFromPassword([]byte(secret), accounts.PasswordCost)
	if err != nil {
		return []byte("$2a$12$invalidinvalidinvalidinvalidinvalidinvalidinvalidinval")
	}
	return hash
})

func writeAuthSession(
	w http.ResponseWriter,
	r *http.Request,
	database *db.Database,
	user *db.User,
	status int,
) {
	writeAuthSessionWith(w, r, database, user, status, nil)
}

func writeAuthSessionWith(
	w http.ResponseWriter,
	r *http.Request,
	database *db.Database,
	user *db.User,
	status int,
	extra map[string]any,
) {
	proof, ok := signInProof(w, r)
	if !ok {
		return
	}
	if asked, err := requireSecondFactorChallenge(w, r, database, user.ID, proof.JKT); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if asked {
		return
	}
	writeVerifiedSession(w, r, database, user, status, extra, signInBinding{jkt: proof.JKT})
}

func writeVerifiedSession(
	w http.ResponseWriter,
	r *http.Request,
	database *db.Database,
	user *db.User,
	status int,
	extra map[string]any,
	binding signInBinding,
) {
	if suspended, err := database.AccountSuspended(r.Context(), user.ID); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	} else if suspended {
		writeSuspendedSignIn(w, user.ID)
		return
	}
	trust, err := issueSession(w, r, database, user.ID, binding)
	if err != nil {
		if errors.Is(err, db.ErrDeviceMismatch) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"code":    "device_mismatch",
				"message": "This device's sign-in key doesn't match an existing session on this account. Sign out the old session or remove the stale device and try again.",
			})
			return
		}
		if errors.Is(err, db.ErrDeviceRevoked) {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"code":    "device_revoked",
				"message": "This device was removed from the account and cannot sign in again.",
			})
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	body := map[string]any{
		"user_id":  user.ID,
		"username": user.Username,
		"email":    user.Email,
		"provider": user.Provider,
	}
	if !trust.Confirmed {
		body["device_confirmation_required"] = true
		if trust.Confirmation != nil {
			body["device_confirmation"] = trust.Confirmation
			body["short_code"] = trust.ShortCode
		}
	}
	for key, value := range extra {
		body[key] = value
	}
	writeJSON(w, status, body)
}

func writeSessionCookie(w http.ResponseWriter, r *http.Request, token string, ttl time.Duration) {
	writeAuthCookie(w, r, SessionCookieName, token, ttl)
}

func Logout(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		signer, err := security.SessionSignerFromEnv()
		if err != nil {
			http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
			return
		}
		var bound []*security.SessionClaims
		for _, presented := range presentedSessionTokens(r) {
			if claims, err := signer.Verify(presented.token, presented.kind); err == nil {
				bound = append(bound, claims)
			}
		}
		if len(bound) > 0 {
			proof, ok := signInProof(w, r)
			if !ok {
				return
			}
			for _, claims := range bound {
				if claims.JKT() != proof.JKT {
					continue
				}
				ended, err := database.EndSession(r.Context(), security.HashToken(claims.SessionID))
				if err != nil {
					http.Error(w, "could not revoke session", http.StatusServiceUnavailable)
					return
				}
				accounts.RevokeSession(security.SessionPublicID(claims.SessionID))
				revokeEnded(ended)
			}
		}
		clearAuthCookies(w, r)

		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

type sessionToken struct{ token, kind string }

func presentedSessionTokens(r *http.Request) []sessionToken {
	var tokens []sessionToken
	if token, scheme, ok := accounts.AuthorizationToken(r); ok && scheme == security.DPoPScheme {
		tokens = append(tokens, sessionToken{token, "refresh"}, sessionToken{token, "access"})
	}
	if cookie, err := r.Cookie(RefreshCookieName); err == nil {
		tokens = append(tokens, sessionToken{cookie.Value, "refresh"})
	}
	if cookie, err := r.Cookie(SessionCookieName); err == nil {
		tokens = append(tokens, sessionToken{cookie.Value, "access"})
	}
	return tokens
}

func IsSecureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func SessionCookieSameSite(r *http.Request, secure bool) http.SameSite {
	if secure && r.Header.Get("Origin") != "" {
		return http.SameSiteNoneMode
	}
	return http.SameSiteLaxMode
}
