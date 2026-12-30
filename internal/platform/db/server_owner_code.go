package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"

	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	DefaultServerOwnerCodeTTL         = 30 * time.Minute
	DefaultServerOwnerCodeMaxAttempts = 5

	// 32 unambiguous ASCII uppercase alphanumeric characters (omits 0, 1, I, O).
	// 8 groups of 4 = 32 characters = 160 bits of entropy.
	ownerCodeAlphabet  = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	ownerCodeGroupSize = 4
	ownerCodeGroups    = 8
	ownerCodeLockKey   = "misty_server_owner"
)

var (
	ErrServerAlreadyOwned = errors.New("this server already has an owner")
	ErrOwnerCodeInvalid   = errors.New("that owner code isn't valid")
	ErrOwnerCodeExpired   = errors.New("that owner code has expired")
	ErrOwnerCodeExhausted = errors.New("too many wrong owner code tries; generate a new code on the server")
)

func NormalizeServerOwnerCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		switch r {
		case '-', ' ', '\t', '\r', '\n':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hashServerOwnerCode(raw string) []byte {
	sum := sha256.Sum256([]byte(NormalizeServerOwnerCode(raw)))
	return sum[:]
}

func generateServerOwnerCode() (string, []byte, error) {
	total := ownerCodeGroupSize * ownerCodeGroups
	randomBytes := make([]byte, total)
	if _, err := rand.Read(randomBytes); err != nil {
		return "", nil, err
	}
	var raw strings.Builder
	var formatted strings.Builder
	raw.Grow(total)
	formatted.Grow(total + ownerCodeGroups - 1)
	for i, b := range randomBytes {
		ch := ownerCodeAlphabet[int(b&31)]
		raw.WriteByte(ch)
		if i > 0 && i%ownerCodeGroupSize == 0 {
			formatted.WriteByte('-')
		}
		formatted.WriteByte(ch)
	}
	sum := sha256.Sum256([]byte(raw.String()))
	return formatted.String(), sum[:], nil
}

func (db *Database) IssueServerOwnerCode(ctx context.Context, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = DefaultServerOwnerCodeTTL
	}
	code, hash, err := generateServerOwnerCode()
	if err != nil {
		return "", err
	}
	expiresAt := time.Now().UTC().Add(ttl)
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, ownerCodeLockKey); err != nil {
			return err
		}
		owned, err := hasServerOwnerTx(ctx, tx)
		if err != nil {
			return err
		}
		if owned {
			return ErrServerAlreadyOwned
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM server_owner_codes WHERE used_at IS NULL`); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO server_owner_codes (code_hash, expires_at, attempts, max_attempts) VALUES ($1, $2, 0, $3)`,
			Bytes(hash), expiresAt, DefaultServerOwnerCodeMaxAttempts,
		)
		return err
	})
	if err != nil {
		return "", err
	}
	return code, nil
}

func (db *Database) recordOwnerCodeFailure(ctx context.Context, codeID string) (exhausted bool, err error) {
	failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err = db.serviceTx(failCtx, func(tx *sql.Tx) error {
		var attempts, maxAttempts int
		err := tx.QueryRowContext(failCtx, `
			UPDATE server_owner_codes
			SET attempts = attempts + 1,
			    expires_at = CASE WHEN attempts + 1 >= max_attempts THEN LEAST(expires_at, now()) ELSE expires_at END
			WHERE id = $1::uuid AND used_at IS NULL
			RETURNING attempts, max_attempts`,
			codeID,
		).Scan(&attempts, &maxAttempts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		exhausted = attempts >= maxAttempts
		return nil
	})
	return exhausted, err
}

func (db *Database) verifyOwnerCodeLockTx(ctx context.Context, tx *sql.Tx, rawCode string) (string, error) {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, ownerCodeLockKey); err != nil {
		return "", err
	}
	owned, err := hasServerOwnerTx(ctx, tx)
	if err != nil {
		return "", err
	}
	if owned {
		return "", ErrServerAlreadyOwned
	}
	var id string
	var codeHash []byte
	var expiresAt time.Time
	var attempts, maxAttempts int
	err = tx.QueryRowContext(ctx, `
		SELECT id::text, code_hash, expires_at, attempts, max_attempts
		FROM server_owner_codes
		WHERE used_at IS NULL
		ORDER BY created_at DESC
		LIMIT 1`,
	).Scan(&id, &codeHash, &expiresAt, &attempts, &maxAttempts)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrOwnerCodeInvalid
	}
	if err != nil {
		return "", err
	}
	if attempts >= maxAttempts {
		return "", ErrOwnerCodeExhausted
	}
	if !expiresAt.After(time.Now().UTC()) {
		return "", ErrOwnerCodeExpired
	}
	gotHash := hashServerOwnerCode(rawCode)
	if len(codeHash) != sha256.Size || subtle.ConstantTimeCompare(gotHash, codeHash) != 1 {
		exhausted, recErr := db.recordOwnerCodeFailure(ctx, id)
		if recErr != nil {
			return "", recErr
		}
		if exhausted {
			return "", ErrOwnerCodeExhausted
		}
		return "", ErrOwnerCodeInvalid
	}
	return id, nil
}

func consumeOwnerCodeTx(ctx context.Context, tx *sql.Tx, codeID, userID string) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE server_owner_codes SET used_at = now() WHERE id = $1::uuid AND used_at IS NULL`,
		codeID,
	)
	if err != nil {
		return err
	}
	if changed, _ := res.RowsAffected(); changed != 1 {
		return ErrOwnerCodeInvalid
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO server_owner (id, user_id) VALUES (true, $1)`, userID)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return ErrServerAlreadyOwned
		}
		return err
	}
	return nil
}

func (db *Database) VerifyAndConsumeOwnerCodeTx(ctx context.Context, tx *sql.Tx, rawCode, userID string) error {
	codeID, err := db.verifyOwnerCodeLockTx(ctx, tx, rawCode)
	if err != nil {
		return err
	}
	return consumeOwnerCodeTx(ctx, tx, codeID, userID)
}

func (db *Database) ClaimServerOwner(ctx context.Context, userID, rawCode string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		return db.VerifyAndConsumeOwnerCodeTx(ctx, tx, rawCode, userID)
	})
}

func (db *Database) CreateOwnerWithCode(ctx context.Context, username, email, password, rawCode string) (*User, error) {
	normalizedUsername, err := accounts.NormalizeUsername(username)
	if err != nil {
		return nil, err
	}
	normalizedEmail := accounts.NormalizeEmail(email)
	if err := accounts.ValidateNewPassword(password); err != nil {
		return nil, err
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(password), accounts.PasswordCost)
	if err != nil {
		return nil, err
	}
	userID := uuid.New().String()
	now := time.Now().UTC()

	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		codeID, err := db.verifyOwnerCodeLockTx(ctx, tx, rawCode)
		if err != nil {
			return err
		}
		for key, value := range accounts.RegistrationScope(userID, normalizedEmail) {
			if _, err := tx.ExecContext(ctx, `SELECT set_config($1, $2, true)`, key, value); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO users (id, username, email, password_hash, provider, provider_subject, email_verified_at)
			VALUES ($1, $2, $3, $4, 'misty', NULL, now())`,
			userID, normalizedUsername, normalizedEmail, string(passwordHash),
		); err != nil {
			var pqErr *pq.Error
			if errors.As(err, &pqErr) && pqErr.Constraint == "users_username_unique_idx" {
				return ErrUsernameTaken
			}
			if errors.As(err, &pqErr) && (pqErr.Constraint == "users_email_key" || pqErr.Constraint == "users_email_normalized_unique_idx") {
				return ErrEmailTaken
			}
			return err
		}
		for key, value := range map[string]string{
			rlsModeSetting:        rlsModeService,
			"app.current_user_id": "",
			"app.current_email":   "",
		} {
			if _, err := tx.ExecContext(ctx, `SELECT set_config($1, $2, true)`, key, value); err != nil {
				return err
			}
		}
		return consumeOwnerCodeTx(ctx, tx, codeID, userID)
	})
	if err != nil {
		return nil, err
	}
	return &User{
		ID:        userID,
		Username:  normalizedUsername,
		Email:     normalizedEmail,
		Provider:  "misty",
		CreatedAt: now,
	}, nil
}
