package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

func finishOAuthCallback(w http.ResponseWriter, r *http.Request, database *db.Database, provider string, flow db.OAuthSignInFlow, userID, errorCode string) {
	completion, completionHash := "", ""
	if errorCode == "" {
		var err error
		if completion, err = newGoogleCompletionCode(); err != nil {
			userID, errorCode = "", "oauth_sign_in_failed"
		} else {
			completionHash = security.HashToken(completion)
		}
	}
	expiresAt := time.Now().Add(oauthCompletionTTL)
	if flow.ExpiresAt.Before(expiresAt) {
		expiresAt = flow.ExpiresAt
	}
	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer finishCancel()
	if err := database.FinishOAuthSignInFlow(finishCtx, provider, flow.StateHash, userID, errorCode, completionHash, expiresAt); err != nil {
		googleSignInPage(w, http.StatusInternalServerError, "Could not finish sign-in. Return to Misty and try again.")
		return
	}
	if errorCode != "" && flow.ToWebsite {
		http.Redirect(w, r, websiteURL()+"/signin#"+provider+"_error="+url.QueryEscape(errorCode), http.StatusSeeOther)
		return
	}
	if errorCode != "" {
		googleSignInPage(w, http.StatusBadRequest, oauthSignInError(provider, errorCode))
		return
	}
	if flow.ToWebsite {
		http.Redirect(w, r, websiteURL()+"/signin#"+provider+"_code="+url.QueryEscape(completion), http.StatusSeeOther)
		return
	}
	oauthSignInCompletePage(w, provider, completion, time.Until(expiresAt))
}

func resolveOrCreateOAuthAccount(database *db.Database, provider, emailAddr, subject string) (*db.User, error) {
	existing, _, err := database.GetUserByEmail(emailAddr)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		allowed, err := registrationAllowed(context.Background(), database, emailAddr)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, ErrRegistrationClosed
		}
		if openSignup() {
			hold, err := database.AnyAccount(context.Background())
			if err != nil {
				return nil, err
			}
			user, err := database.OAuthUser(provider, emailAddr, subject)
			if err == nil && hold {
				err = openSignupLimits(context.Background(), database, user.ID)
			}
			return user, err
		}
	}
	return database.OAuthUser(provider, emailAddr, subject)
}

func mapOAuthAccountError(err error) string {
	switch {
	case errors.Is(err, db.ErrPasswordAccount):
		return "password_account"
	case errors.Is(err, db.ErrProviderConflict):
		return "provider_conflict"
	case errors.Is(err, ErrRegistrationClosed):
		return "registration_closed"
	default:
		return "oauth_sign_in_failed"
	}
}

func oauthSignInError(provider, code string) string {
	label := oauthProviderLabel(provider)
	switch code {
	case "access_denied":
		return label + " sign-in was cancelled. Return to Misty to try again."
	case "password_account":
		return "This email already exists as a Misty account. Please return to Misty and sign in with your email and password instead."
	case "provider_conflict":
		return "This email already exists as a Misty account under a different sign-in method. Please return to Misty and sign in with its original method."
	case "registration_closed":
		return "This server isn't taking new accounts. Ask its operator for access."
	default:
		return "Could not verify your " + label + " account. Return to Misty and try again."
	}
}

func oauthSignInCompletePage(w http.ResponseWriter, provider, code string, remaining time.Duration) {
	label := oauthProviderLabel(provider)
	seconds := max(int(remaining/time.Second), 1)
	link := "misty://auth/" + provider + "/complete?code=" + url.QueryEscape(code)
	display := code[:googleCompletionLength/2] + "-" + code[googleCompletionLength/2:]
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta http-equiv="refresh" content="0;url=%[1]s"><title>Misty sign-in</title><style>%[3]s%[4]s</style></head><body><main><div class="live"><h1>You're signed in</h1><p>%[6]s confirmed your account. Misty will finish signing in as soon as it opens.</p><a class="cta" href="%[1]s">Open Misty</a><div class="divider"></div><p class="label">Didn't open automatically? Enter this code in Misty:</p><div class="code-box"><code>%[2]s</code></div><p class="note">This code works once and expires %[5]s. Never share it. If you didn't start signing in to Misty on this device, close this tab.</p></div><div class="expired"><h1>This code has expired</h1><p>If Misty isn't signed in yet, return to it and sign in with %[6]s again. You can close this tab.</p></div></main></body></html>`,
		html.EscapeString(link), html.EscapeString(display), googleSignInStyle, fmt.Sprintf(googleSignInExpiryStyle, seconds), googleCompletionLifetime(remaining), html.EscapeString(label))
}

func exchangeGitHubIdentity(ctx context.Context, clientID, clientSecret, redirectURI, code, verifier string) (subject, emailAddr string, err error) {
	form := url.Values{
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	httpClient := &http.Client{Timeout: 15 * time.Second}
	tokenReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://github.com/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenReq.Header.Set("Accept", "application/json")
	tokenRes, err := httpClient.Do(tokenReq)
	if err != nil {
		return "", "", err
	}
	defer tokenRes.Body.Close()
	var tokenBody struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(tokenRes.Body, 1<<20)).Decode(&tokenBody); err != nil || tokenBody.AccessToken == "" {
		return "", "", errors.New("github token exchange failed")
	}

	// Fetch stable GitHub user ID (provider_subject).
	userReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return "", "", err
	}
	userReq.Header.Set("Authorization", "Bearer "+tokenBody.AccessToken)
	userReq.Header.Set("Accept", "application/vnd.github+json")
	userReq.Header.Set("User-Agent", "misty-server")
	userRes, err := httpClient.Do(userReq)
	if err != nil {
		return "", "", err
	}
	defer userRes.Body.Close()
	var ghUser struct {
		ID int64 `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(userRes.Body, 1<<20)).Decode(&ghUser); err != nil || ghUser.ID <= 0 {
		return "", "", errors.New("github user lookup failed")
	}
	subject = strconv.FormatInt(ghUser.ID, 10)

	// Fetch verified GitHub email addresses.
	emailReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user/emails", nil)
	if err != nil {
		return "", "", err
	}
	emailReq.Header.Set("Authorization", "Bearer "+tokenBody.AccessToken)
	emailReq.Header.Set("Accept", "application/vnd.github+json")
	emailReq.Header.Set("User-Agent", "misty-server")
	emailRes, err := httpClient.Do(emailReq)
	if err != nil {
		return "", "", err
	}
	defer emailRes.Body.Close()
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := json.NewDecoder(io.LimitReader(emailRes.Body, 1<<20)).Decode(&emails); err != nil {
		return "", "", err
	}
	for _, e := range emails {
		if e.Primary && e.Verified && strings.TrimSpace(e.Email) != "" {
			return subject, strings.ToLower(strings.TrimSpace(e.Email)), nil
		}
	}
	for _, e := range emails {
		if e.Verified && strings.TrimSpace(e.Email) != "" {
			return subject, strings.ToLower(strings.TrimSpace(e.Email)), nil
		}
	}
	return "", "", errors.New("github account has no verified email")
}

func exchangeAppleIdentity(ctx context.Context, clientID, clientSecret, redirectURI, code, expectedNonce string) (subject, emailAddr string, err error) {
	form := url.Values{
		"client_id":     {clientID},
		"client_secret": {clientSecret},
		"code":          {code},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {redirectURI},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://appleid.apple.com/auth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&tok); err != nil || tok.IDToken == "" {
		return "", "", errors.New("apple token exchange failed")
	}
	payload, err := appleKeys.validate(ctx, tok.IDToken, clientID)
	if err != nil {
		return "", "", err
	}
	if payload.Subject == "" || payload.Issuer != "https://appleid.apple.com" || payload.Audience != clientID || payload.Expires <= time.Now().Unix() {
		return "", "", errors.New("invalid apple identity claims")
	}
	gotNonce, _ := payload.Claims["nonce"].(string)
	if expectedNonce == "" || subtle.ConstantTimeCompare([]byte(gotNonce), []byte(expectedNonce)) != 1 {
		return "", "", errors.New("apple nonce mismatch")
	}
	verifiedClaim := payload.Claims["email_verified"]
	verified := verifiedClaim == true || verifiedClaim == "true"
	addr, _ := payload.Claims["email"].(string)
	addr = strings.ToLower(strings.TrimSpace(addr))
	if addr == "" || !verified {
		return "", "", errors.New("apple email unverified")
	}
	return payload.Subject, addr, nil
}
