package api

import (
	"errors"
	"net/http"
	"net/mail"
	"strings"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func ServerCapabilities(database *db.Database, googleSignIn *GoogleSignInService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if database == nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		hasOwner, err := database.HasServerOwner(r.Context())
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		google := googleSignInConfigured()
		if googleSignIn != nil {
			google = googleSignIn.Enabled()
		}
		writeJSON(w, http.StatusOK, map[string]bool{
			"google_sign_in": google,
			"has_owner":      hasOwner,
		})
	}
}

func RedeemOwnerCode(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		var body struct {
			Code     string `json:"code"`
			Username string `json:"username"`
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		code := strings.TrimSpace(body.Code)
		email := strings.TrimSpace(body.Email)
		if code == "" || strings.TrimSpace(body.Username) == "" || email == "" || body.Password == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"code":    "invalid_request",
				"message": "owner code, username, email, and password are required",
			})
			return
		}
		if address, err := mail.ParseAddress(email); err != nil || address.Address != email {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"code":    "invalid_email",
				"message": "enter a valid email address",
			})
			return
		}
		if _, err := accounts.NormalizeUsername(body.Username); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"code":    "invalid_username",
				"message": err.Error(),
			})
			return
		}
		if err := accounts.ValidateNewPassword(body.Password); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"code":    "invalid_password",
				"message": err.Error(),
			})
			return
		}
		if err := checkNewPasswordBreached(r.Context(), body.Password); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"code":    "password_breached",
				"message": err.Error(),
			})
			return
		}
		proof, ok := signInProof(w, r)
		if !ok {
			return
		}
		if database == nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		user, err := database.CreateOwnerWithCode(r.Context(), body.Username, email, body.Password, code)
		if err != nil {
			writeOwnerCodeError(w, err)
			return
		}
		writeVerifiedSession(w, r, database, user, http.StatusCreated, nil, signInBinding{jkt: proof.JKT})
	}
}

func ClaimOwnerCode(database *db.Database) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		userID, ok := requireHumanOwner(w, r, database)
		if !ok {
			return
		}
		var body struct {
			Code string `json:"code"`
		}
		if decodeJSON(w, r, &body) != nil {
			return
		}
		code := strings.TrimSpace(body.Code)
		if code == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"code":    "invalid_request",
				"message": "owner code is required",
			})
			return
		}
		if database == nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if err := database.ClaimServerOwner(r.Context(), userID, code); err != nil {
			writeOwnerCodeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeOwnerCodeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrServerAlreadyOwned):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":    "server_already_owned",
			"message": "This server already has an owner. Sign in with that account.",
		})
	case errors.Is(err, db.ErrOwnerCodeInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"code":    "invalid_owner_code",
			"message": "That owner code didn't work. Check it and try again.",
		})
	case errors.Is(err, db.ErrOwnerCodeExpired):
		writeJSON(w, http.StatusGone, map[string]string{
			"code":    "owner_code_expired",
			"message": "That owner code has expired. Generate a new code on the server.",
		})
	case errors.Is(err, db.ErrOwnerCodeExhausted):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{
			"code":    "owner_code_exhausted",
			"message": "Too many wrong owner code tries. Generate a new code on the server.",
		})
	case errors.Is(err, db.ErrEmailTaken):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":    "email_taken",
			"message": "That email is already registered. Sign in with it and enter the owner code.",
		})
	case errors.Is(err, db.ErrUsernameTaken):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":    "username_taken",
			"message": err.Error(),
		})
	case errors.Is(err, db.ErrInvalidUsername):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"code":    "invalid_username",
			"message": err.Error(),
		})
	case errors.Is(err, accounts.ErrInvalidPassword):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"code":    "invalid_password",
			"message": err.Error(),
		})
	case errors.Is(err, db.ErrAccountNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{
			"code":    "account_not_found",
			"message": "account not found",
		})
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}
