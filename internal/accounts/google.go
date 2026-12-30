package accounts

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

var ErrEmailTaken = errors.New("email already registered")
var ErrProviderConflict = errors.New("this email belongs to an existing account; use its original sign-in method")

var ErrPasswordAccount = errors.New("this email signs in with a password")

func (db Store) GoogleUser(email, subject string) (*User, error) {
	return db.OAuthUser("google", email, subject)
}

func (db Store) OAuthUser(provider, email, subject string) (*User, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider != "google" && provider != "github" && provider != "apple" {
		return nil, errors.New("unsupported identity provider")
	}
	email = NormalizeEmail(email)
	if email == "" || subject == "" {
		return nil, errors.New("OAuth identity is incomplete")
	}
	var id, storedEmail, lifecycle string
	err := db.Transaction(context.Background(), map[string]string{"app.rls_mode": "service"}, func(tx *sql.Tx) error {
		return tx.QueryRowContext(context.Background(), `SELECT id,email,lifecycle_state FROM users WHERE provider=$1 AND provider_subject=$2`, provider, subject).Scan(&id, &storedEmail, &lifecycle)
	})
	if err == nil {
		if lifecycle != "active" {
			return nil, ErrProviderConflict
		}
		if storedEmail != email {
			err = db.Transaction(context.Background(), UserScope(id), func(tx *sql.Tx) error {
				_, err := tx.ExecContext(context.Background(), `UPDATE users SET email=$2, email_verified_at=now() WHERE id=$1`, id, email)
				return err
			})
			if err != nil {
				return nil, ErrProviderConflict
			}
		}
		return db.GetUserByID(id)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	existing, _, err := db.GetUserByEmail(email)
	if err != nil {
		return nil, err
	}
	if sameOAuthIdentity(existing, provider, subject) {
		return existing, nil
	}
	if existing != nil {
		return nil, emailTakenBy(existing)
	}
	username := DefaultUsernameForEmail(email)
	for attempt := 0; attempt < 3; attempt++ {
		user, err := db.createIdentity(username, email, "", provider, subject, true)
		if err == nil {
			return user, nil
		}
		if errors.Is(err, ErrUsernameTaken) {
			username = usernameWithSuffix(username)
			continue
		}
		existing, _, lookupErr := db.GetUserByEmail(email)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if sameOAuthIdentity(existing, provider, subject) {
			return existing, nil
		}
		if existing != nil {
			return nil, emailTakenBy(existing)
		}
		if errors.Is(err, ErrEmailTaken) {
			return nil, ErrProviderConflict
		}
		return nil, err
	}
	return nil, ErrUsernameTaken
}

func usernameWithSuffix(username string) string {
	return username[:min(len(username), 20)] + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
}

func sameOAuthIdentity(existing *User, provider, subject string) bool {
	return existing != nil && existing.Provider == provider && existing.ProviderSubject == subject
}

func emailTakenBy(existing *User) error {
	if existing.Provider == "misty" {
		return ErrPasswordAccount
	}
	return ErrProviderConflict
}
