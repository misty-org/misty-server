package api

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const googleSignInTTL = 10 * time.Minute

// googleCompletionTTL is how long the code on the browser's last page works once it is shown.
const googleCompletionTTL = 5 * time.Minute

const googleSignInCookie = "misty_google_sign_in"

const googleSignInWebsiteMark = ".website"

type googleSignInStore interface {
	CreateOAuthSignInFlow(context.Context, db.OAuthSignInFlow) error
	AdvanceOAuthSignInFlow(context.Context, string, string, string, string) (db.OAuthSignInFlow, error)
	FinishOAuthSignInFlow(context.Context, string, string, string, string, string, time.Time) error
	ConsumeOAuthSignInFlow(context.Context, string, string, string) (*db.OAuthSignInFlow, error)
	GoogleUser(string, string) (*db.User, error)
	GetUserByID(string) (*db.User, error)
	CreateGoogleReauthenticationToken(context.Context, string, string) error
}

type GoogleSignInService struct {
	store    googleSignInStore
	oauth    oauth2.Config
	startURL string
	validate func(context.Context, string, string) (*googleIdentity, error)
	session  func(http.ResponseWriter, *http.Request, *db.User)
}

func NewGoogleSignInService(database *db.Database) (*GoogleSignInService, error) {
	s := &GoogleSignInService{store: database, validate: newGoogleKeySet().validate}
	s.session = func(w http.ResponseWriter, r *http.Request, u *db.User) {
		writeAuthSession(w, r, database, u, http.StatusOK)
	}
	clientID := strings.TrimSpace(config.Getenv("GOOGLE_CLIENT_ID"))
	secret := strings.TrimSpace(config.Getenv("GOOGLE_CLIENT_SECRET"))
	if clientID == "" && secret == "" {
		return s, nil
	}
	if clientID == "" {
		return nil, errors.New("GOOGLE_CLIENT_ID is required: set it in <MISTY_ROOT>/.env/server/oauth.env")
	}
	if secret == "" {
		return nil, errors.New("GOOGLE_CLIENT_SECRET is required: set it in <MISTY_ROOT>/.env/server/oauth.env")
	}
	callback := strings.TrimRight(strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL")), "/") + "/auth/google/callback"
	u, err := url.Parse(callback)
	if err != nil || ValidatePublicURL(callback) != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("MISTY_PUBLIC_API_URL must be an HTTPS URL (HTTP allowed on localhost) for Google sign-in's callback")
	}
	s.oauth = oauth2.Config{ClientID: clientID, ClientSecret: secret, RedirectURL: callback, Endpoint: google.Endpoint, Scopes: []string{"openid", "email", "profile"}}
	s.startURL = strings.TrimSuffix(callback, "callback") + "start"
	return s, nil
}

func (s *GoogleSignInService) Enabled() bool {
	return s != nil && s.oauth.ClientID != ""
}

func googleSignInConfigured() bool {
	return strings.TrimSpace(config.Getenv("GOOGLE_CLIENT_ID")) != "" &&
		strings.TrimSpace(config.Getenv("GOOGLE_CLIENT_SECRET")) != ""
}

func (s *GoogleSignInService) Available() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]bool{"enabled": s.oauth.ClientID != ""})
	}
}

func (s *GoogleSignInService) enabled(w http.ResponseWriter) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if s.oauth.ClientID == "" {
		http.Error(w, "Google sign-in is not configured", http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (s *GoogleSignInService) Begin() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.enabled(w) {
			return
		}
		var body struct {
			Reauthenticate bool `json:"reauthenticate"`
			Website        bool `json:"website"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		reauthenticateID := ""
		if body.Reauthenticate {
			id, err := sessionUserID(r, nil)
			if err != nil || id == "" {
				http.Error(w, "sign in before reauthenticating", http.StatusUnauthorized)
				return
			}
			user, err := s.store.GetUserByID(id)
			if err != nil || user == nil || user.Provider != "google" {
				http.Error(w, "Google reauthentication is unavailable", http.StatusForbidden)
				return
			}
			reauthenticateID = id
		}
		state, err := security.GenerateSecureToken()
		if err != nil {
			http.Error(w, "internal error", 500)
			return
		}
		poll, err := security.GenerateSecureToken()
		if err != nil {
			http.Error(w, "internal error", 500)
			return
		}
		nonce, err := security.GenerateSecureToken()
		if err != nil {
			http.Error(w, "internal error", 500)
			return
		}
		flow := db.OAuthSignInFlow{Provider: "google", StateHash: security.HashToken(state), PollHash: security.HashToken(poll), Nonce: nonce, Verifier: oauth2.GenerateVerifier(), ExpiresAt: time.Now().Add(googleSignInTTL)}
		flow.ReauthenticateUserID = reauthenticateID
		if err = s.store.CreateOAuthSignInFlow(r.Context(), flow); err != nil {
			http.Error(w, "internal error", 500)
			return
		}
		launch := s.startURL + "?state=" + url.QueryEscape(state)
		if body.Website {
			launch += "&to=website"
		}
		writeJSON(w, http.StatusCreated, map[string]any{"url": launch, "flow_token": poll, "expires_in": int(googleSignInTTL.Seconds())})
	}
}

func (s *GoogleSignInService) Start() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.enabled(w) {
			return
		}
		state := r.URL.Query().Get("state")
		if state == "" || len(r.URL.Query()["state"]) != 1 {
			googleSignInPage(w, 400, "Invalid Google sign-in. Return to Misty and try again.")
			return
		}
		flow, err := s.store.AdvanceOAuthSignInFlow(r.Context(), "google", security.HashToken(state), "pending", "started")
		if err != nil {
			googleSignInPage(w, 400, "This sign-in link has expired. Return to Misty and try again.")
			return
		}
		bound := state
		if r.URL.Query().Get("to") == "website" {
			bound += googleSignInWebsiteMark
		}
		http.SetCookie(w, &http.Cookie{Name: googleSignInCookie, Value: bound, Path: "/", HttpOnly: true, Secure: strings.HasPrefix(s.oauth.RedirectURL, "https:"), SameSite: http.SameSiteLaxMode, MaxAge: int(googleSignInTTL.Seconds())})
		options := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(flow.Verifier), oauth2.SetAuthURLParam("nonce", flow.Nonce), oauth2.SetAuthURLParam("prompt", "select_account")}
		http.Redirect(w, r, s.oauth.AuthCodeURL(state, options...), http.StatusSeeOther)
	}
}

func (s *GoogleSignInService) Callback() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.enabled(w) {
			return
		}
		state := r.URL.Query().Get("state")
		cookie, err := r.Cookie(googleSignInCookie)
		bound, toWebsite := "", false
		if err == nil {
			bound, toWebsite = strings.CutSuffix(cookie.Value, googleSignInWebsiteMark)
		}
		if err != nil || state == "" || len(r.URL.Query()["state"]) != 1 || subtle.ConstantTimeCompare([]byte(state), []byte(bound)) != 1 {
			googleSignInPage(w, 400, "Google sign-in could not be verified. Return to Misty and try again.")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: googleSignInCookie, Value: "", Path: "/", HttpOnly: true, Secure: strings.HasPrefix(s.oauth.RedirectURL, "https:"), SameSite: http.SameSiteLaxMode, MaxAge: -1})
		flow, err := s.store.AdvanceOAuthSignInFlow(r.Context(), "google", security.HashToken(state), "started", "exchanging")
		if err != nil {
			googleSignInPage(w, 400, "This Google sign-in has expired or was already used.")
			return
		}
		userID, errorCode := "", "google_sign_in_failed"
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		if r.URL.Query().Get("error") == "access_denied" {
			errorCode = "access_denied"
		} else if r.URL.Query().Get("error") == "" && len(r.URL.Query()["code"]) == 1 && r.URL.Query().Get("code") != "" {
			token, exchangeErr := s.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(flow.Verifier))
			if exchangeErr == nil {
				raw, _ := token.Extra("id_token").(string)
				payload, validationErr := s.validate(ctx, raw, s.oauth.ClientID)
				if validationErr == nil && validGoogleIdentity(payload, flow.Nonce, s.oauth.ClientID) {
					email, _ := payload.Claims["email"].(string)
					user, accountErr := s.googleAccount(flow, payload, email)
					if accountErr == nil && user != nil {
						userID = user.ID
						errorCode = ""
					} else if errors.Is(accountErr, db.ErrPasswordAccount) {
						errorCode = "password_account"
					} else if errors.Is(accountErr, db.ErrProviderConflict) {
						errorCode = "provider_conflict"
					} else if errors.Is(accountErr, ErrRegistrationClosed) {
						errorCode = "registration_closed"
					}
				}
			}
		}
		completion, completionHash := "", ""
		if errorCode == "" {
			if completion, err = newGoogleCompletionCode(); err != nil {
				userID, errorCode = "", "google_sign_in_failed"
			} else {
				completionHash = security.HashToken(completion)
			}
		}
		expiresAt := time.Now().Add(googleCompletionTTL)
		if flow.ExpiresAt.Before(expiresAt) {
			expiresAt = flow.ExpiresAt
		}
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer finishCancel()
		if err = s.store.FinishOAuthSignInFlow(finishCtx, "google", flow.StateHash, userID, errorCode, completionHash, expiresAt); err != nil {
			googleSignInPage(w, 500, "Could not finish sign-in. Return to Misty and try again.")
			return
		}
		if errorCode != "" && toWebsite {
			http.Redirect(w, r, websiteURL()+"/signin#google_error="+url.QueryEscape(errorCode), http.StatusSeeOther)
			return
		}
		if errorCode != "" {
			googleSignInPage(w, 400, googleSignInError(errorCode))
			return
		}
		if toWebsite {
			http.Redirect(w, r, websiteURL()+"/signin#google_code="+url.QueryEscape(completion), http.StatusSeeOther)
			return
		}
		googleSignInCompletePage(w, completion, time.Until(expiresAt))
	}
}
