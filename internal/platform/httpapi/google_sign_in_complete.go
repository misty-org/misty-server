package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const googleCompletionAlphabet = "ABCDEFGHJKMNPQRSTVWXYZ23456789"

const googleCompletionLength = 10

func newGoogleCompletionCode() (string, error) {
	code := make([]byte, 0, googleCompletionLength)
	buffer := make([]byte, 32)
	limit := byte(256 - 256%len(googleCompletionAlphabet))
	for len(code) < googleCompletionLength {
		if _, err := rand.Read(buffer); err != nil {
			return "", err
		}
		for _, value := range buffer {
			if value < limit && len(code) < googleCompletionLength {
				code = append(code, googleCompletionAlphabet[int(value)%len(googleCompletionAlphabet)])
			}
		}
	}
	return string(code), nil
}

func normalizeGoogleCompletionCode(raw string) string {
	var code strings.Builder
	for _, character := range strings.ToUpper(raw) {
		switch {
		case character == '-' || character == ' ':
			continue
		case strings.ContainsRune(googleCompletionAlphabet, character):
			code.WriteRune(character)
		default:
			return ""
		}
	}
	if code.Len() != googleCompletionLength {
		return ""
	}
	return code.String()
}

func validGoogleIdentity(p *googleIdentity, nonce, clientID string) bool {
	if p == nil || p.Subject == "" || (p.Issuer != "https://accounts.google.com" && p.Issuer != "accounts.google.com") || p.Audience != clientID || p.Expires <= time.Now().Unix() {
		return false
	}
	email, _ := p.Claims["email"].(string)
	verified, _ := p.Claims["email_verified"].(bool)
	gotNonce, _ := p.Claims["nonce"].(string)
	azp, _ := p.Claims["azp"].(string)
	return verified && strings.TrimSpace(email) != "" && nonce != "" && subtle.ConstantTimeCompare([]byte(gotNonce), []byte(nonce)) == 1 && (azp == "" || azp == clientID)
}

func (s *GoogleSignInService) Complete() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.enabled(w) {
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
		flow, err := s.store.ConsumeOAuthSignInFlow(r.Context(), "google", security.HashToken(body.Token), completionHash)
		if errors.Is(err, db.ErrOAuthFlowNeedsCode) {
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "confirm"})
			return
		}
		if errors.Is(err, db.ErrOAuthFlowInvalid) {
			writeJSON(w, http.StatusGone, map[string]string{"error": err.Error()})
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
			writeJSON(w, http.StatusConflict, map[string]string{"error": googleSignInError(flow.ErrorCode)})
			return
		}
		user, err := s.store.GetUserByID(flow.UserID)
		if err != nil || user == nil || user.Provider != "google" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Google sign-in is no longer available for this account"})
			return
		}
		if flow.ReauthenticateUserID != "" {
			if user.ID != flow.ReauthenticateUserID {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Google account does not match"})
				return
			}
			token, err := security.GenerateSecureToken()
			if err != nil {
				http.Error(w, "internal error", 500)
				return
			}
			if err = s.store.CreateGoogleReauthenticationToken(r.Context(), user.ID, security.HashToken(token)); err != nil {
				http.Error(w, "internal error", 500)
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"reauthentication_token": token})
			return
		}
		s.session(w, r, user)
	}
}

func (s *GoogleSignInService) googleAccount(flow db.OAuthSignInFlow, payload *googleIdentity, email string) (*db.User, error) {
	if flow.ReauthenticateUserID == "" {
		if gate, ok := s.store.(interface {
			accountCounter
			GetUserByEmail(string) (*db.User, string, error)
		}); ok {
			if existing, _, err := gate.GetUserByEmail(email); err != nil {
				return nil, err
			} else if existing == nil {
				allowed, err := registrationAllowed(context.Background(), gate, email)
				if err != nil {
					return nil, err
				}
				if !allowed {
					return nil, ErrRegistrationClosed
				}
				if holder, ok := s.store.(interface {
					SetAccountLimits(context.Context, string, db.AccountLimits) error
				}); ok && openSignup() {
					hold, err := gate.AnyAccount(context.Background())
					if err != nil {
						return nil, err
					}
					user, err := s.store.GoogleUser(email, payload.Subject)
					if err == nil && hold {
						err = openSignupLimits(context.Background(), holder, user.ID)
					}
					return user, err
				}
			}
		}
		return s.store.GoogleUser(email, payload.Subject)
	}
	user, err := s.store.GetUserByID(flow.ReauthenticateUserID)
	if err != nil {
		return nil, err
	}
	if user == nil || user.Provider != "google" || user.ProviderSubject != payload.Subject {
		return nil, db.ErrProviderConflict
	}
	return user, nil
}

func googleSignInError(code string) string {
	switch code {
	case "access_denied":
		return "Google sign-in was cancelled. Return to Misty to try again."
	case "password_account":
		return "This email already exists as a Misty account. Please return to Misty and sign in with your email and password instead."
	case "provider_conflict":
		return "This email already exists as a Misty account under a different Google account. Please return to Misty and sign in with that Google account instead."
	case "registration_closed":
		return "This server isn't taking new accounts. Ask its operator for access."
	default:
		return "Could not verify your Google account. Return to Misty and try again."
	}
}

const googleSignInStyle = `
:root{color-scheme:dark light;--bg:#111110;--card:#181817;--well:#121211;--line:rgba(243,241,234,.09);--line-strong:rgba(243,241,234,.16);--fg:#f3f1ea;--muted:#a19f97;--dim:#73716a;--btn-bg:#f3f1ea;--btn-fg:#111110;--btn-hover:#ffffff}
@media (prefers-color-scheme:light){:root{--bg:#f6f5f0;--card:#ffffff;--well:#f1efe9;--line:rgba(17,17,16,.09);--line-strong:rgba(17,17,16,.16);--fg:#141413;--muted:#5c5b56;--dim:#84827b;--btn-bg:#141413;--btn-fg:#f6f5f0;--btn-hover:#262624}}
*{box-sizing:border-box}
body{margin:0;min-height:100dvh;display:grid;place-items:center;padding:24px;background:var(--bg);color:var(--fg);font:15px/1.55 -apple-system,BlinkMacSystemFont,"Inter","Segoe UI",Roboto,sans-serif;-webkit-font-smoothing:antialiased}
main{width:100%;max-width:400px;background:var(--card);border:1px solid var(--line);border-radius:16px;padding:32px 28px}
h1{margin:0 0 8px;font-size:20px;font-weight:600;letter-spacing:-.02em;line-height:1.25}
p{margin:0;color:var(--muted);font-size:14px;line-height:1.55}
.cta{display:flex;align-items:center;justify-content:center;width:100%;margin-top:22px;padding:11px 16px;border-radius:10px;background:var(--btn-bg);color:var(--btn-fg);font-size:14px;font-weight:550;text-decoration:none;transition:background .15s ease}
.cta:hover{background:var(--btn-hover)}
.divider{height:1px;background:var(--line);margin:24px 0 18px}
.label{font-size:12px;color:var(--dim);margin-bottom:10px}
.code-box{display:flex;align-items:center;justify-content:center;padding:14px 16px;border-radius:10px;background:var(--well);border:1px solid var(--line-strong)}
code{font:600 22px/1 ui-monospace,SFMono-Regular,Menlo,Monaco,Consolas,monospace;letter-spacing:.14em;color:var(--fg);user-select:all;-webkit-user-select:all}
.note{margin-top:16px;font-size:12.5px;color:var(--dim);line-height:1.5}
`

// googleSignInExpiryStyle takes the code off the page when it stops working. The page runs no script, so an animation
// that lasts as long as the code does swaps the two halves at its end.
const googleSignInExpiryStyle = `
.live{animation:%[1]ds step-end forwards leave}
.expired{visibility:hidden;max-height:0;overflow:hidden;animation:%[1]ds step-end forwards arrive}
@keyframes leave{to{visibility:hidden;max-height:0;overflow:hidden}}
@keyframes arrive{to{visibility:visible;max-height:none}}
`

func googleCompletionLifetime(remaining time.Duration) string {
	minutes := int(remaining.Round(time.Minute) / time.Minute)
	switch {
	case minutes < 1:
		return "in less than a minute"
	case minutes == 1:
		return "in 1 minute"
	default:
		return fmt.Sprintf("in %d minutes", minutes)
	}
}

func googleSignInCompletePage(w http.ResponseWriter, code string, remaining time.Duration) {
	seconds := max(int(remaining/time.Second), 1)
	link := "misty://auth/google/complete?code=" + url.QueryEscape(code)
	display := code[:googleCompletionLength/2] + "-" + code[googleCompletionLength/2:]
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta http-equiv="refresh" content="0;url=%[1]s"><title>Misty sign-in</title><style>%[3]s%[4]s</style></head><body><main><div class="live"><h1>You're signed in</h1><p>Google confirmed your account. Misty will finish signing in as soon as it opens.</p><a class="cta" href="%[1]s">Open Misty</a><div class="divider"></div><p class="label">Didn't open automatically? Enter this code in Misty:</p><div class="code-box"><code>%[2]s</code></div><p class="note">This code works once and expires %[5]s. Never share it. If you didn't start signing in to Misty on this device, close this tab.</p></div><div class="expired"><h1>This code has expired</h1><p>If Misty isn't signed in yet, return to it and sign in with Google again. You can close this tab.</p></div></main></body></html>`,
		html.EscapeString(link), html.EscapeString(display), googleSignInStyle, fmt.Sprintf(googleSignInExpiryStyle, seconds), googleCompletionLifetime(remaining))
}

func googleSignInPage(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Misty sign-in</title><style>%[2]s</style></head><body><main><h1>Misty sign-in</h1><p>%[1]s</p></main></body></html>`,
		html.EscapeString(message), googleSignInStyle)
}
