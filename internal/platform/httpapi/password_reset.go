package api

import (
	"context"
	"errors"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/email"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const passwordResetQueueTimeout = 30 * time.Second

func passwordResetLink(serverOrigin, token string) string {
	return websiteURL() + "/reset-password#server=" + url.QueryEscape(serverHost(serverOrigin)) + "&token=" + url.QueryEscape(token)
}

func ForgotPassword(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var body struct {
			Email string `json:"email"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		address := accounts.NormalizeEmail(body.Email)
		if address == "" {
			http.Error(w, "email required", http.StatusBadRequest)
			return
		}
		if !email.Configured() {
			writeJSON(w, http.StatusForbidden, map[string]string{"code": "password_reset_unavailable", "message": "This server doesn't send email, so only whoever runs it can reset your password. Ask them for a sign-in link."})
			return
		}
		requests := addressFailureCaps(r, "password-reset", address)
		if lockedOut(w, r, database, requests, "too many password resets; try again later") {
			return
		}
		recordFailure(r, database, requests)
		token, err := security.GenerateSecureToken()
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		// Looked up apart from the answer, whose timing would otherwise show whether the account exists.
		go queuePasswordReset(context.WithoutCancel(r.Context()), database, address, security.HashToken(token), passwordResetLink(publicServerOrigin(r), token))
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "check_email"})
	}
}

func queuePasswordReset(ctx context.Context, database *db.Database, address, tokenHash, link string) {
	ctx, cancel := context.WithTimeout(ctx, passwordResetQueueTimeout)
	defer cancel()
	if err := database.QueuePasswordReset(ctx, address, tokenHash, link, time.Now().Add(db.PasswordResetTTL)); err != nil {
		log.Printf("password reset not queued: %v", err)
	}
}

type passwordResetRefusal struct {
	status  int
	message string
}

var passwordResetRefusals = map[string]passwordResetRefusal{
	"expired":           {http.StatusBadRequest, "This link has expired or was already used. Ask for a new one."},
	"weak_password":     {http.StatusBadRequest, accounts.ErrInvalidPassword.Error()},
	"breached_password": {http.StatusBadRequest, errPasswordBreached.Error()},
	"failed":            {http.StatusInternalServerError, "Misty couldn't reset your password. Try again."},
}

// ResetForgottenPassword answers an app or the website's own server with JSON. A form comes from
// the website for a server someone else runs, and goes back to the website with the result.
func ResetForgottenPassword(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		var body struct {
			Token    string `json:"token"`
			Password string `json:"password"`
		}
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		form := mediaType == "application/x-www-form-urlencoded"
		if form {
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			body.Token, body.Password = r.PostFormValue("token"), r.PostFormValue("password")
		} else if decodeJSON(w, r, &body) != nil {
			return
		}
		guesses := passwordResetTokenCaps(r)
		if lockedOut(w, r, database, guesses, "too many attempts; try again later") {
			return
		}
		result := resetForgottenPassword(r, database, body.Token, body.Password)
		switch result {
		case "expired":
			recordFailure(r, database, guesses)
		case "reset":
			clearFailures(r, database, guesses)
		}
		if form {
			http.Redirect(w, r, websiteURL()+"/reset-password?result="+result, http.StatusSeeOther)
			return
		}
		if refusal, refused := passwordResetRefusals[result]; refused {
			writeJSON(w, refusal.status, map[string]string{"code": result, "message": refusal.message})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": result})
	}
}

func resetForgottenPassword(r *http.Request, database *db.Database, token, password string) string {
	if accounts.ValidateNewPassword(password) != nil {
		return "weak_password"
	}
	tokenHash := security.HashToken(strings.TrimSpace(token))
	userID, err := database.PasswordResetAccount(r.Context(), tokenHash, time.Now())
	if err == nil {
		if checkNewPasswordBreached(r.Context(), password) != nil {
			return "breached_password"
		}
		err = database.ResetPassword(r.Context(), userID, tokenHash, password, "", time.Now())
	}
	switch {
	case errors.Is(err, db.ErrPasswordResetTokenInvalid), errors.Is(err, db.ErrNoPasswordAccount):
		return "expired"
	case err != nil:
		log.Printf("password not reset: %v", err)
		return "failed"
	}
	if user, err := database.GetUserByID(userID); err == nil && user != nil {
		clearFailures(r, database, passwordFailureCaps(r, user.Email))
	}
	return "reset"
}
