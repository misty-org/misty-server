package db

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"
)

var (
	ErrOAuthFlowInvalid         = errors.New("sign-in expired; please try again")
	ErrOAuthFlowNeedsCode       = errors.New("finish signing in with the code from your browser")
	ErrEmailCodeRateLimited     = errors.New("too many code requests for this email; wait a few minutes and try again")
	ErrEmailCodeTooManyAttempts = errors.New("too many failed code attempts for this email; wait 15 minutes and try again")
	ErrEmailCodeExpired         = errors.New("that sign-in code expired or was not found; request a new code")
	ErrEmailCodeInvalid         = errors.New("incorrect sign-in code")
)

const (
	emailCodeRequestWindow = 15 * time.Minute
	emailCodeMaxRequests   = 5
	emailCodeAttemptWindow = 15 * time.Minute
	emailCodeMaxAttempts   = 5
	emailCodeLockDuration  = 15 * time.Minute
)

type OAuthSignInFlow struct {
	StateHash string
	Provider  string
	PollHash  string
	Nonce     string
	Verifier  string
	ToWebsite bool
	UserID    string
	ErrorCode string
	ExpiresAt time.Time
	// ReauthenticateUserID is set when someone signed in proves who they are again.
	ReauthenticateUserID string
}

func (db *Database) CreateOAuthSignInFlow(ctx context.Context, flow OAuthSignInFlow) error {
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_sign_in_flows WHERE expires_at<=NOW()`); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			ctx,
			`INSERT INTO oauth_sign_in_flows(state_hash,provider,poll_hash,nonce,verifier,to_website,expires_at,reauthenticate_user_id) VALUES($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''))`,
			flow.StateHash, flow.Provider, flow.PollHash, flow.Nonce, flow.Verifier, flow.ToWebsite, flow.ExpiresAt, flow.ReauthenticateUserID,
		)
		return err
	})
}

func (db *Database) AdvanceOAuthSignInFlow(ctx context.Context, provider, stateHash, from, to string) (OAuthSignInFlow, error) {
	var flow OAuthSignInFlow
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(
			ctx,
			`UPDATE oauth_sign_in_flows SET phase=$4 WHERE provider=$1 AND state_hash=$2 AND phase=$3 AND expires_at>NOW()
			 RETURNING state_hash,provider,nonce,verifier,to_website,expires_at,COALESCE(reauthenticate_user_id,'')`,
			provider, stateHash, from, to,
		).Scan(&flow.StateHash, &flow.Provider, &flow.Nonce, &flow.Verifier, &flow.ToWebsite, &flow.ExpiresAt, &flow.ReauthenticateUserID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrOAuthFlowInvalid
	}
	return flow, err
}

func (db *Database) FinishOAuthSignInFlow(ctx context.Context, provider, stateHash, userID, errorCode, completionHash string, expiresAt time.Time) error {
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		result, err := tx.ExecContext(
			ctx,
			`UPDATE oauth_sign_in_flows
			 SET phase='ready',user_id=NULLIF($3,''),error_code=$4,completion_hash=$5,expires_at=LEAST(expires_at,$6),verifier='',nonce=''
			 WHERE provider=$1 AND state_hash=$2 AND phase='exchanging' AND expires_at>NOW()`,
			provider, stateHash, userID, errorCode, completionHash, expiresAt,
		)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err == nil && count != 1 {
			return ErrOAuthFlowInvalid
		}
		return err
	})
}

func (db *Database) ConsumeOAuthSignInFlow(ctx context.Context, provider, pollHash, completionHash string) (*OAuthSignInFlow, error) {
	var result *OAuthSignInFlow
	var refused error
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var flow OAuthSignInFlow
		var phase, storedCompletion string
		err := tx.QueryRowContext(
			ctx,
			`SELECT provider,phase,COALESCE(user_id,''),error_code,to_website,completion_hash,COALESCE(reauthenticate_user_id,'')
			 FROM oauth_sign_in_flows
			 WHERE provider=$1 AND poll_hash=$2 AND expires_at>NOW()
			 FOR UPDATE`,
			provider, pollHash,
		).Scan(&flow.Provider, &phase, &flow.UserID, &flow.ErrorCode, &flow.ToWebsite, &storedCompletion, &flow.ReauthenticateUserID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrOAuthFlowInvalid
		}
		if err != nil {
			return err
		}
		if phase != "ready" {
			return nil
		}
		if flow.ErrorCode == "" {
			if completionHash == "" && storedCompletion != "" {
				refused = ErrOAuthFlowNeedsCode
				return nil
			}
			if storedCompletion == "" || subtle.ConstantTimeCompare([]byte(storedCompletion), []byte(completionHash)) != 1 {
				refused = ErrOAuthFlowInvalid
				_, err = tx.ExecContext(ctx, `DELETE FROM oauth_sign_in_flows WHERE provider=$1 AND poll_hash=$2`, provider, pollHash)
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM oauth_sign_in_flows WHERE provider=$1 AND poll_hash=$2`, provider, pollHash); err != nil {
			return err
		}
		result = &flow
		return nil
	})
	if err == nil && refused != nil {
		return nil, refused
	}
	return result, err
}

// ReserveEmailSignInRequest enforces the per-email code request rate limit in the database.
// It NEVER resets failed_attempts or locked_until so requesting a new code cannot bypass attempt limits.
func (db *Database) ReserveEmailSignInRequest(ctx context.Context, email string, now time.Time) error {
	addr := strings.ToLower(strings.TrimSpace(email))
	if addr == "" {
		return ErrEmailCodeInvalid
	}
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM email_sign_in_codes WHERE expires_at<=NOW()`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO email_sign_in_limits(email,request_window_start,request_count,attempt_window_start,failed_attempts,updated_at)
			 VALUES($1,$2,0,$2,0,$2)
			 ON CONFLICT (email) DO NOTHING`,
			addr, now,
		); err != nil {
			return err
		}
		var reqWindow time.Time
		var reqCount int
		var lockedUntil sql.NullTime
		if err := tx.QueryRowContext(
			ctx,
			`SELECT request_window_start,request_count,locked_until FROM email_sign_in_limits WHERE email=$1 FOR UPDATE`,
			addr,
		).Scan(&reqWindow, &reqCount, &lockedUntil); err != nil {
			return err
		}
		if lockedUntil.Valid && lockedUntil.Time.After(now) {
			return ErrEmailCodeTooManyAttempts
		}
		if now.Sub(reqWindow) >= emailCodeRequestWindow {
			reqWindow = now
			reqCount = 0
		}
		if reqCount >= emailCodeMaxRequests {
			return ErrEmailCodeRateLimited
		}
		reqCount++
		_, err := tx.ExecContext(
			ctx,
			`UPDATE email_sign_in_limits
			 SET request_window_start=$2,request_count=$3,updated_at=$4
			 WHERE email=$1`,
			addr, reqWindow, reqCount, now,
		)
		return err
	})
}

// SaveEmailSignInCode stores a hashed OTP code for an email without modifying attempt counters or locks.
func (db *Database) SaveEmailSignInCode(ctx context.Context, email, codeHash string, expiresAt time.Time) error {
	addr := strings.ToLower(strings.TrimSpace(email))
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(
			ctx,
			`INSERT INTO email_sign_in_codes(email,code_hash,expires_at,created_at)
			 VALUES($1,$2,$3,NOW())
			 ON CONFLICT (email) DO UPDATE SET code_hash=EXCLUDED.code_hash,expires_at=EXCLUDED.expires_at,created_at=NOW()`,
			addr, codeHash, expiresAt,
		)
		return err
	})
}

// VerifyEmailSignInCode checks the hashed OTP code in Postgres and enforces per-email attempt limits across servers.
func (db *Database) VerifyEmailSignInCode(ctx context.Context, email, codeHash string, now time.Time) error {
	addr := strings.ToLower(strings.TrimSpace(email))
	if addr == "" || codeHash == "" {
		return ErrEmailCodeInvalid
	}
	var outcome error
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO email_sign_in_limits(email,request_window_start,request_count,attempt_window_start,failed_attempts,updated_at)
			 VALUES($1,$2,0,$2,0,$2)
			 ON CONFLICT (email) DO NOTHING`,
			addr, now,
		); err != nil {
			return err
		}
		var attemptWindow time.Time
		var failedAttempts int
		var lockedUntil sql.NullTime
		if err := tx.QueryRowContext(
			ctx,
			`SELECT attempt_window_start,failed_attempts,locked_until FROM email_sign_in_limits WHERE email=$1 FOR UPDATE`,
			addr,
		).Scan(&attemptWindow, &failedAttempts, &lockedUntil); err != nil {
			return err
		}
		if lockedUntil.Valid && lockedUntil.Time.After(now) {
			outcome = ErrEmailCodeTooManyAttempts
			return nil
		}
		if now.Sub(attemptWindow) >= emailCodeAttemptWindow {
			attemptWindow = now
			failedAttempts = 0
		}

		var storedHash string
		var expiresAt time.Time
		codeErr := tx.QueryRowContext(
			ctx,
			`SELECT code_hash,expires_at FROM email_sign_in_codes WHERE email=$1 FOR UPDATE`,
			addr,
		).Scan(&storedHash, &expiresAt)

		recordFailure := func(defaultErr error) error {
			failedAttempts++
			var nextLock any = nil
			if failedAttempts >= emailCodeMaxAttempts {
				nextLock = now.Add(emailCodeLockDuration)
				_, _ = tx.ExecContext(ctx, `DELETE FROM email_sign_in_codes WHERE email=$1`, addr)
				outcome = ErrEmailCodeTooManyAttempts
			} else {
				outcome = defaultErr
			}
			_, err := tx.ExecContext(
				ctx,
				`UPDATE email_sign_in_limits
				 SET attempt_window_start=$2,failed_attempts=$3,locked_until=$4,updated_at=$5
				 WHERE email=$1`,
				addr, attemptWindow, failedAttempts, nextLock, now,
			)
			return err
		}

		if errors.Is(codeErr, sql.ErrNoRows) || !expiresAt.After(now) {
			if codeErr == nil {
				_, _ = tx.ExecContext(ctx, `DELETE FROM email_sign_in_codes WHERE email=$1`, addr)
			}
			return recordFailure(ErrEmailCodeExpired)
		}
		if codeErr != nil {
			return codeErr
		}
		if subtle.ConstantTimeCompare([]byte(storedHash), []byte(codeHash)) != 1 {
			return recordFailure(ErrEmailCodeInvalid)
		}

		// Valid code: consume one-time code and clear failed attempts.
		if _, err := tx.ExecContext(ctx, `DELETE FROM email_sign_in_codes WHERE email=$1`, addr); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			ctx,
			`UPDATE email_sign_in_limits
			 SET attempt_window_start=$2,failed_attempts=0,locked_until=NULL,updated_at=$2
			 WHERE email=$1`,
			addr, now,
		)
		return err
	})
	if err != nil {
		return err
	}
	return outcome
}
