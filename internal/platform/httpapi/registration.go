package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
)

var ErrRegistrationClosed = errors.New("registration_closed")

type accountCounter interface {
	AnyAccount(context.Context) (bool, error)
	PendingAccountInvitation(context.Context, string) (bool, error)
}

func openSignup() bool {
	return strings.TrimSpace(config.Getenv("MISTY_OPEN_SIGNUP")) == "on"
}

func openSignupLimits(ctx context.Context, store interface {
	SetAccountLimits(context.Context, string, db.AccountLimits) error
}, userID string) error {
	limits, err := signupLimits()
	if err != nil {
		return err
	}
	return store.SetAccountLimits(ctx, userID, limits)
}

func ValidateSignupLimits() error {
	_, err := signupLimits()
	return err
}

func signupLimits() (db.AccountLimits, error) {
	raw := strings.TrimSpace(config.Getenv("MISTY_SIGNUP_LIMITS"))
	if raw == "unlimited" {
		return db.AccountLimits{}, nil
	}
	var storage, devices, coreAllowance int64
	coreModels := db.CoreModelsFree
	base := db.AccountLimits{StorageBytes: &storage, Devices: &devices, CoreAllowanceCents: &coreAllowance, CoreModels: &coreModels}
	var parsed operatorLimits
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed.fields == nil {
		return base, fmt.Errorf("MISTY_SIGNUP_LIMITS must be a limits object or unlimited: set it in misty.conf [server]")
	}
	limits, err := parsed.apply(base)
	if err != nil {
		return base, fmt.Errorf("MISTY_SIGNUP_LIMITS: %w", err)
	}
	return limits, nil
}

func registrationAllowed(ctx context.Context, store accountCounter, email string) (bool, error) {
	exists, err := store.AnyAccount(ctx)
	if err != nil || !exists {
		return !exists, err
	}
	if openSignup() {
		return true, nil
	}
	return store.PendingAccountInvitation(ctx, email)
}

func writeRegistrationClosed(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{"code": "registration_closed", "message": "This server takes new accounts by invitation. Ask someone who uses it to invite you."})
}
