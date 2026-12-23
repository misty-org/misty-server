package db

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"golang.org/x/crypto/bcrypt"
)

const (
	PasswordResetTTL    = 30 * time.Minute
	passwordResetResend = 2 * time.Minute
)

var ErrPasswordResetTokenInvalid = errors.New("password reset token is invalid or expired")

func (db *Database) GrantPasswordReset(ctx context.Context, userID, hashedToken string, expiresAt time.Time) error {
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO password_reset_tokens (user_id, hashed_token, expires_at)
			 VALUES ($1, $2, $3)
			 ON CONFLICT (user_id)
			 DO UPDATE SET hashed_token = EXCLUDED.hashed_token, expires_at = EXCLUDED.expires_at, created_at = NOW()`,
			userID, hashedToken, expiresAt)
		return err
	})
}

// QueuePasswordReset emails the account at this address a link, or word to use Google when it has
// no password. An unknown address, or one emailed moments ago, gets nothing.
func (db *Database) QueuePasswordReset(ctx context.Context, email, hashedToken, link string, expiresAt time.Time) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		var userID, recipient, provider string
		err := tx.QueryRowContext(ctx, `SELECT id,email,provider FROM users WHERE LOWER(email)=$1 AND lifecycle_state='active'`,
			accounts.NormalizeEmail(email)).Scan(&userID, &recipient, &provider)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if provider != "misty" {
			_, err = tx.ExecContext(ctx, `INSERT INTO email_outbox(kind,user_id,recipient) SELECT 'password_reset_google',$1,$2
				WHERE NOT EXISTS (SELECT 1 FROM email_outbox WHERE user_id=$1 AND kind='password_reset_google'
					AND created_at>now()-$3*interval '1 second')`, userID, recipient, passwordResetResend.Seconds())
			return err
		}
		granted, err := tx.ExecContext(ctx, `INSERT INTO password_reset_tokens(user_id,hashed_token,expires_at) VALUES($1,$2,$3)
			ON CONFLICT (user_id) DO UPDATE SET hashed_token=EXCLUDED.hashed_token,expires_at=EXCLUDED.expires_at,created_at=now()
			WHERE password_reset_tokens.created_at<now()-$4*interval '1 second'`,
			userID, hashedToken, expiresAt, passwordResetResend.Seconds())
		if err != nil {
			return err
		}
		if count, err := granted.RowsAffected(); err != nil || count == 0 {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE email_outbox SET state='cancelled',cancel_reason='superseded',link=NULL,updated_at=now()
			WHERE user_id=$1 AND kind='password_reset' AND state='pending'`, userID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO email_outbox(kind,user_id,recipient,link) VALUES('password_reset',$1,$2,$3)`, userID, recipient, link)
		return err
	})
}

func (db *Database) PasswordResetAccount(ctx context.Context, hashedToken string, now time.Time) (string, error) {
	var userID string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT user_id FROM password_reset_tokens WHERE hashed_token=$1 AND expires_at>$2`, hashedToken, now).Scan(&userID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrPasswordResetTokenInvalid
	}
	return userID, err
}

func (db *Database) ResetPassword(ctx context.Context, userID, hashedToken, newPassword, keepSessionHash string, now time.Time) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), accounts.PasswordCost)
	if err != nil {
		return err
	}
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var expiresAt time.Time
		err := tx.QueryRowContext(ctx,
			`SELECT expires_at FROM password_reset_tokens WHERE user_id=$1 AND hashed_token=$2 FOR UPDATE`,
			userID, hashedToken).Scan(&expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPasswordResetTokenInvalid
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM password_reset_tokens WHERE user_id=$1`, userID); err != nil {
			return err
		}
		if !expiresAt.After(now) {
			return ErrPasswordResetTokenInvalid
		}
		result, err := tx.ExecContext(ctx,
			`UPDATE users SET password_hash=$1 WHERE id=$2 AND provider='misty' AND lifecycle_state='active'`,
			string(hash), userID)
		if err != nil {
			return err
		}
		if rows, err := result.RowsAffected(); err != nil {
			return err
		} else if rows != 1 {
			return ErrNoPasswordAccount
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=$1 AND token_hash<>$2 AND parent_hash IS DISTINCT FROM $2`, userID, keepSessionHash)
		return err
	})
}

func rollbackTx(tx *sql.Tx) {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		log.Println("Failed to rollback transaction:", err)
	}
}
