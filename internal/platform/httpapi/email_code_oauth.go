package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/email"
	"github.com/misty-org/misty-server/internal/platform/security"
	"golang.org/x/oauth2"
)

const (
	oauthSignInTTL     = 10 * time.Minute
	oauthCompletionTTL = 5 * time.Minute
	emailCodeTTL       = 10 * time.Minute
	appleKeysURL       = "https://appleid.apple.com/auth/keys"
	githubSignInCookie = "misty_github_sign_in"
	appleSignInCookie  = "misty_apple_sign_in"
)

var appleKeys = &googleKeySet{
	url:    appleKeysURL,
	client: &http.Client{Timeout: 10 * time.Second},
	now:    time.Now,
}

func generateSixDigitCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func oauthProviderClient(provider string) (clientID, clientSecret string) {
	switch provider {
	case "github":
		return strings.TrimSpace(config.Getenv("MISTY_GITHUB_CLIENT_ID")),
			strings.TrimSpace(config.Getenv("MISTY_GITHUB_CLIENT_SECRET"))
	case "apple":
		return strings.TrimSpace(config.Getenv("MISTY_APPLE_CLIENT_ID")),
			strings.TrimSpace(config.Getenv("MISTY_APPLE_CLIENT_SECRET"))
	default:
		return "", ""
	}
}

func oauthPublicCallbackURL(r *http.Request, provider string) (startURL, callbackURL string) {
	base := strings.TrimRight(strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL")), "/")
	if base == "" {
		base = publicServerOrigin(r) + "/v1"
	}
	return base + "/auth/" + provider + "/start", base + "/auth/" + provider + "/callback"
}

func oauthProviderLabel(provider string) string {
	switch provider {
	case "github":
		return "GitHub"
	case "apple":
		return "Apple"
	default:
		return provider
	}
}

func AuthProviders() http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ghID, ghSecret := oauthProviderClient("github")
		appleID, appleSecret := oauthProviderClient("apple")
		writeJSON(w, http.StatusOK, map[string]bool{
			"email_code": email.Configured() || strings.TrimSpace(config.Getenv("MISTY_DEV_EMAIL_CODE")) == "1",
			"github":     ghID != "" && ghSecret != "",
			"apple":      appleID != "" && appleSecret != "",
		})
	}
}

// BeginOAuthSignIn starts a stored flow (matching POST /auth/google) for GitHub or Apple sign-in.
func BeginOAuthSignIn(database *db.Database, provider string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		clientID, clientSecret := oauthProviderClient(provider)
		if clientID == "" || clientSecret == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"code":  "provider_not_configured",
				"error": oauthProviderLabel(provider) + " sign-in is not configured on this server.",
			})
			return
		}
		var body struct {
			Website bool `json:"website"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		state, err := security.GenerateSecureToken()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		poll, err := security.GenerateSecureToken()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		nonce, err := security.GenerateSecureToken()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		flow := db.OAuthSignInFlow{
			StateHash: security.HashToken(state),
			Provider:  provider,
			PollHash:  security.HashToken(poll),
			Nonce:     nonce,
			Verifier:  oauth2.GenerateVerifier(),
			ToWebsite: body.Website,
			ExpiresAt: time.Now().Add(oauthSignInTTL),
		}
		if err := database.CreateOAuthSignInFlow(r.Context(), flow); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		startURL, _ := oauthPublicCallbackURL(r, provider)
		launch := startURL + "?state=" + url.QueryEscape(state)
		writeJSON(w, http.StatusCreated, map[string]any{
			"url":        launch,
			"flow_token": poll,
			"expires_in": int(oauthSignInTTL.Seconds()),
		})
	}
}

// StartOAuthSignIn advances the stored flow from pending -> started and redirects the browser to GitHub or Apple.
func StartOAuthSignIn(database *db.Database, provider string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		label := oauthProviderLabel(provider)
		clientID, clientSecret := oauthProviderClient(provider)
		if clientID == "" || clientSecret == "" {
			googleSignInPage(w, http.StatusServiceUnavailable, label+" sign-in is not configured on this server.")
			return
		}
		state := r.URL.Query().Get("state")
		if state == "" || len(r.URL.Query()["state"]) != 1 {
			googleSignInPage(w, http.StatusBadRequest, "Invalid "+label+" sign-in. Return to Misty and try again.")
			return
		}
		flow, err := database.AdvanceOAuthSignInFlow(r.Context(), provider, security.HashToken(state), "pending", "started")
		if err != nil {
			googleSignInPage(w, http.StatusBadRequest, "This sign-in link has expired. Return to Misty and try again.")
			return
		}
		_, redirectURI := oauthPublicCallbackURL(r, provider)
		isHTTPS := strings.HasPrefix(redirectURI, "https:")

		if provider == "github" {
			http.SetCookie(w, &http.Cookie{
				Name:     githubSignInCookie,
				Value:    state,
				Path:     "/",
				HttpOnly: true,
				Secure:   isHTTPS,
				SameSite: http.SameSiteLaxMode,
				MaxAge:   int(oauthSignInTTL.Seconds()),
			})
			cfg := oauth2.Config{
				ClientID:     clientID,
				ClientSecret: clientSecret,
				RedirectURL:  redirectURI,
				Endpoint: oauth2.Endpoint{
					AuthURL:  "https://github.com/login/oauth/authorize",
					TokenURL: "https://github.com/login/oauth/access_token",
				},
				Scopes: []string{"read:user", "user:email"},
			}
			target := cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(flow.Verifier))
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}

		// Apple uses response_mode=form_post (a cross-site POST callback).
		// SameSite=Lax cookies are not sent on cross-site POSTs; use SameSite=None; Secure over HTTPS.
		if isHTTPS {
			http.SetCookie(w, &http.Cookie{
				Name:     appleSignInCookie,
				Value:    state,
				Path:     "/",
				HttpOnly: true,
				Secure:   true,
				SameSite: http.SameSiteNoneMode,
				MaxAge:   int(oauthSignInTTL.Seconds()),
			})
		}
		target := "https://appleid.apple.com/auth/authorize?" + url.Values{
			"client_id":     {clientID},
			"redirect_uri":  {redirectURI},
			"response_type": {"code"},
			"response_mode": {"form_post"},
			"scope":         {"name email"},
			"state":         {state},
			"nonce":         {flow.Nonce},
		}.Encode()
		http.Redirect(w, r, target, http.StatusSeeOther)
	}
}

// CallbackGitHubSignIn handles GitHub's browser redirect callback, creates/resolves the Misty account,
// stores a one-time completion code, and renders the completion page without calling writeAuthSession.
func CallbackGitHubSignIn(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		clientID, clientSecret := oauthProviderClient("github")
		if clientID == "" || clientSecret == "" {
			googleSignInPage(w, http.StatusServiceUnavailable, "GitHub sign-in is not configured on this server.")
			return
		}
		state := r.URL.Query().Get("state")
		cookie, err := r.Cookie(githubSignInCookie)
		_, redirectURI := oauthPublicCallbackURL(r, "github")
		isHTTPS := strings.HasPrefix(redirectURI, "https:")
		http.SetCookie(w, &http.Cookie{Name: githubSignInCookie, Value: "", Path: "/", HttpOnly: true, Secure: isHTTPS, SameSite: http.SameSiteLaxMode, MaxAge: -1})
		if err != nil || state == "" || len(r.URL.Query()["state"]) != 1 || subtle.ConstantTimeCompare([]byte(state), []byte(cookie.Value)) != 1 {
			googleSignInPage(w, http.StatusBadRequest, "GitHub sign-in could not be verified. Return to Misty and try again.")
			return
		}
		flow, err := database.AdvanceOAuthSignInFlow(r.Context(), "github", security.HashToken(state), "started", "exchanging")
		if err != nil {
			googleSignInPage(w, http.StatusBadRequest, "This GitHub sign-in has expired or was already used.")
			return
		}

		userID, errorCode := "", "oauth_sign_in_failed"
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		if r.URL.Query().Get("error") == "access_denied" {
			errorCode = "access_denied"
		} else if r.URL.Query().Get("error") == "" && len(r.URL.Query()["code"]) == 1 && r.URL.Query().Get("code") != "" {
			subject, emailAddr, exchErr := exchangeGitHubIdentity(ctx, clientID, clientSecret, redirectURI, r.URL.Query().Get("code"), flow.Verifier)
			if exchErr == nil && subject != "" && emailAddr != "" {
				user, accountErr := resolveOrCreateOAuthAccount(database, "github", emailAddr, subject)
				if accountErr == nil && user != nil {
					userID = user.ID
					errorCode = ""
				} else {
					errorCode = mapOAuthAccountError(accountErr)
				}
			}
		}
		finishOAuthCallback(w, r, database, "github", flow, userID, errorCode)
	}
}

// CallbackAppleSignIn handles Apple's cross-site form_post callback, verifies the signed Apple ID token
// (including nonce binding), creates/resolves the Misty account, and issues a one-time completion code.
func CallbackAppleSignIn(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		clientID, clientSecret := oauthProviderClient("apple")
		if clientID == "" || clientSecret == "" {
			googleSignInPage(w, http.StatusServiceUnavailable, "Apple sign-in is not configured on this server.")
			return
		}
		if err := r.ParseForm(); err != nil {
			googleSignInPage(w, http.StatusBadRequest, "Apple sign-in could not be read. Return to Misty and try again.")
			return
		}
		state := strings.TrimSpace(r.FormValue("state"))
		code := strings.TrimSpace(r.FormValue("code"))
		oauthErr := strings.TrimSpace(r.FormValue("error"))
		_, redirectURI := oauthPublicCallbackURL(r, "apple")
		if strings.HasPrefix(redirectURI, "https:") {
			if cookie, err := r.Cookie(appleSignInCookie); err == nil {
				http.SetCookie(w, &http.Cookie{Name: appleSignInCookie, Value: "", Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode, MaxAge: -1})
				if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(cookie.Value)) != 1 {
					googleSignInPage(w, http.StatusBadRequest, "Apple sign-in could not be verified. Return to Misty and try again.")
					return
				}
			}
		}
		if state == "" {
			googleSignInPage(w, http.StatusBadRequest, "Apple sign-in could not be verified. Return to Misty and try again.")
			return
		}
		flow, err := database.AdvanceOAuthSignInFlow(r.Context(), "apple", security.HashToken(state), "started", "exchanging")
		if err != nil {
			googleSignInPage(w, http.StatusBadRequest, "This Apple sign-in has expired or was already used.")
			return
		}

		userID, errorCode := "", "oauth_sign_in_failed"
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		if oauthErr == "user_cancelled_authorize" || oauthErr == "access_denied" {
			errorCode = "access_denied"
		} else if oauthErr == "" && code != "" {
			subject, emailAddr, exchErr := exchangeAppleIdentity(ctx, clientID, clientSecret, redirectURI, code, flow.Nonce)
			if exchErr == nil && subject != "" && emailAddr != "" {
				user, accountErr := resolveOrCreateOAuthAccount(database, "apple", emailAddr, subject)
				if accountErr == nil && user != nil {
					userID = user.ID
					errorCode = ""
				} else {
					errorCode = mapOAuthAccountError(accountErr)
				}
			}
		}
		finishOAuthCallback(w, r, database, "apple", flow, userID, errorCode)
	}
}

// CompleteOAuthSignIn is called from the Misty app (with DPoP proof & CSRF header) to finish GitHub or Apple sign-in.
func CompleteOAuthSignIn(database *db.Database, provider string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		label := oauthProviderLabel(provider)
		clientID, clientSecret := oauthProviderClient(provider)
		if clientID == "" || clientSecret == "" {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": label + " sign-in is not configured"})
			return
		}
		var body struct {
			Token          string `json:"flow_token"`
			CompletionCode string `json:"completion_code"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		if body.Token == "" || len(body.Token) > 256 || len(body.CompletionCode) > 64 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid sign-in token"})
			return
		}
		completionHash := ""
		if strings.TrimSpace(body.CompletionCode) != "" {
			code := normalizeGoogleCompletionCode(body.CompletionCode)
			if code == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "That code is not valid. Check the code shown in your browser."})
				return
			}
			completionHash = security.HashToken(code)
		}
		flow, err := database.ConsumeOAuthSignInFlow(r.Context(), provider, security.HashToken(body.Token), completionHash)
		if errors.Is(err, db.ErrOAuthFlowNeedsCode) {
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "confirm"})
			return
		}
		if errors.Is(err, db.ErrOAuthFlowInvalid) {
			writeJSON(w, http.StatusGone, map[string]string{"error": label + " sign-in expired; please try again"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			return
		}
		if flow == nil {
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "pending"})
			return
		}
		if flow.ErrorCode == "registration_closed" {
			writeRegistrationClosed(w)
			return
		}
		if flow.ErrorCode != "" {
			writeJSON(w, http.StatusConflict, map[string]string{"error": oauthSignInError(provider, flow.ErrorCode)})
			return
		}
		user, err := database.GetUserByID(flow.UserID)
		if err != nil || user == nil || user.Provider != provider {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": label + " sign-in is no longer available for this account"})
			return
		}
		writeAuthSession(w, r, database, user, http.StatusOK)
	}
}
