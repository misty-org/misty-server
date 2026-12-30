package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/email"
	"github.com/misty-org/misty-server/internal/platform/security"
)

// StartEmailCodeSignIn generates a database-backed 6-digit OTP code with per-email request limits.
// Requesting a new code never resets failed verification attempt limits.
func StartEmailCodeSignIn(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var body struct {
			Email string `json:"email"`
		}
		if err := decodeJSON(w, r, &body); err != nil {
			return
		}
		addr := strings.ToLower(strings.TrimSpace(body.Email))
		if addr == "" || !strings.Contains(addr, "@") || len(addr) > 320 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_email", "error": "Enter a valid email address."})
			return
		}
		devMode := strings.TrimSpace(config.Getenv("MISTY_DEV_EMAIL_CODE")) == "1"
		if !email.Configured() && !devMode {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"code":  "email_not_configured",
				"error": "Email sign-in codes require email delivery to be configured on this server.",
			})
			return
		}
		now := time.Now()
		if err := database.ReserveEmailSignInRequest(r.Context(), addr, now); err != nil {
			switch {
			case errors.Is(err, db.ErrEmailCodeRateLimited):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "rate_limited", "error": err.Error()})
			case errors.Is(err, db.ErrEmailCodeTooManyAttempts):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "too_many_attempts", "error": err.Error()})
			default:
				writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "failed", "error": "Could not prepare a sign-in code."})
			}
			return
		}

		user, _, err := database.GetUserByEmail(addr)
		if err != nil || user == nil {
			// Return accepted without leaking account existence.
			writeJSON(w, http.StatusAccepted, map[string]any{"sent": true})
			return
		}
		code, err := generateSixDigitCode()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "failed", "error": "Could not generate a sign-in code."})
			return
		}
		if err := database.SaveEmailSignInCode(r.Context(), addr, security.HashToken(code), now.Add(emailCodeTTL)); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "failed", "error": "Could not store sign-in code."})
			return
		}

		if email.Configured() {
			client, err := email.FromEnv()
			if err != nil {
				log.Printf("email code client error: %v", err)
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "email_not_configured", "error": "Email delivery is not available right now."})
				return
			}
			msg := email.Message{
				To:      addr,
				Subject: "Your Misty sign-in code: " + code,
				Text:    fmt.Sprintf("Your Misty sign-in code is %s. It expires in 10 minutes.\n\nIf you did not request this code, ignore this message.", code),
				HTML:    fmt.Sprintf("<p>Your Misty sign-in code is <strong>%s</strong>.</p><p>It expires in 10 minutes.</p>", code),
			}
			if err := client.Send(r.Context(), msg); err != nil {
				log.Printf("email code send failed: %v", err)
				writeJSON(w, http.StatusBadGateway, map[string]string{"code": "send_failed", "error": "Could not send the sign-in code email."})
				return
			}
		} else if devMode {
			log.Printf("[dev email-code] sign-in code for %s: %s", addr, code)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"sent": true})
	}
}

// VerifyEmailCodeSignIn verifies the database-backed OTP code with per-email attempt limits and issues a DPoP-bound session.
func VerifyEmailCodeSignIn(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var body struct {
			Email string `json:"email"`
			Code  string `json:"code"`
		}
		if err := decodeJSON(w, r, &body); err != nil {
			return
		}
		addr := strings.ToLower(strings.TrimSpace(body.Email))
		code := strings.TrimSpace(body.Code)
		if addr == "" || len(code) != 6 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_code", "error": "Enter the 6-digit code from your email."})
			return
		}
		if err := database.VerifyEmailSignInCode(r.Context(), addr, security.HashToken(code), time.Now()); err != nil {
			switch {
			case errors.Is(err, db.ErrEmailCodeTooManyAttempts):
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"code": "too_many_attempts", "error": err.Error()})
			case errors.Is(err, db.ErrEmailCodeExpired):
				writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "expired", "error": err.Error()})
			case errors.Is(err, db.ErrEmailCodeInvalid):
				writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "invalid_code", "error": err.Error()})
			default:
				writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "failed", "error": "Could not verify sign-in code."})
			}
			return
		}
		user, _, err := database.GetUserByEmail(addr)
		if err != nil || user == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "not_found", "error": "No account found for that email."})
			return
		}
		writeAuthSession(w, r, database, user, http.StatusOK)
	}
}
