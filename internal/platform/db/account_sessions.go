package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/security"
)

type AccountSession struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Client       string    `json:"client"`
	Platform     string    `json:"platform"`
	AppVersion   string    `json:"app_version"`
	DeviceID     string    `json:"device_id,omitempty"`
	SecondFactor bool      `json:"second_factor"`
	CreatedAt    time.Time `json:"created_at"`
	LastUsedAt   time.Time `json:"last_used_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	Current      bool      `json:"current"`
}

func (db *Database) AccountSessions(ctx context.Context, userID, currentHash string) ([]AccountSession, error) {
	out := []AccountSession{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT token_hash,name,client,platform,app_version,COALESCE(device_id,''),
			second_factor_at IS NOT NULL,created_at,last_used_at,LEAST(expires_at,last_used_at+make_interval(secs => $2))
			FROM sessions WHERE user_id=$1 AND expires_at>now() AND last_used_at>now()-make_interval(secs => $2)
			ORDER BY last_used_at DESC, created_at DESC`, userID, accounts.SessionIdleTTL.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var hash string
			var session AccountSession
			if err := rows.Scan(&hash, &session.Name, &session.Client, &session.Platform, &session.AppVersion, &session.DeviceID,
				&session.SecondFactor, &session.CreatedAt, &session.LastUsedAt, &session.ExpiresAt); err != nil {
				return err
			}
			session.ID = security.SessionPublicIDFromHash(hash)
			session.Current = currentHash != "" && hash == currentHash
			out = append(out, session)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) AccountSessionLive(ctx context.Context, publicID, userID string) (bool, error) {
	if publicID == "" || userID == "" {
		return false, nil
	}
	live := false
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id
			WHERE s.user_id=$2 AND misty_session_public_id(s.token_hash)=$1 AND s.expires_at>clock_timestamp()
			AND s.last_used_at>clock_timestamp()-make_interval(secs => $3) AND u.lifecycle_state='active')`,
			publicID, userID, accounts.SessionIdleTTL.Seconds()).Scan(&live)
	})
	return live, err
}

func (db *Database) SignOutAccountSession(ctx context.Context, userID, sessionID string) ([]string, error) {
	var ended []string
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var err error
		ended, err = signOutSessionTx(ctx, tx, userID, sessionID)
		return err
	})
	return ended, err
}

func signOutAccountSessionTx(ctx context.Context, tx *sql.Tx, userID, sessionID string) (bool, error) {
	ended, err := signOutSessionTx(ctx, tx, userID, sessionID)
	return len(ended) > 0, err
}

func signOutSessionTx(ctx context.Context, tx *sql.Tx, userID, sessionID string) ([]string, error) {
	if sessionID == "" {
		return nil, nil
	}
	return endSessionsTx(ctx, tx, `DELETE FROM sessions WHERE user_id=$1 AND (misty_session_public_id(token_hash)=$2
		OR parent_hash IN (SELECT token_hash FROM sessions WHERE user_id=$1 AND misty_session_public_id(token_hash)=$2))
		RETURNING token_hash`, userID, sessionID)
}

func (db *Database) SignOutOtherSessions(ctx context.Context, userID, currentHash string) ([]string, error) {
	var ended []string
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var err error
		ended, err = signOutOtherSessionsTx(ctx, tx, userID, currentHash)
		return err
	})
	return ended, err
}

func signOutOtherSessionsTx(ctx context.Context, tx *sql.Tx, userID, currentHash string) ([]string, error) {
	return endSessionsTx(ctx, tx, `DELETE FROM sessions WHERE user_id=$1 AND token_hash<>$2 AND parent_hash IS DISTINCT FROM $2
		RETURNING token_hash`, userID, currentHash)
}

func endSessionsTx(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ended := []string{}
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, err
		}
		ended = append(ended, security.SessionPublicIDFromHash(hash))
	}
	return ended, rows.Err()
}

func (db *Database) EndSession(ctx context.Context, sessionHash string) ([]string, error) {
	var ended []string
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var err error
		ended, err = endSessionsTx(ctx, tx, `DELETE FROM sessions WHERE token_hash=$1 OR parent_hash=$1 RETURNING token_hash`, sessionHash)
		return err
	})
	return ended, err
}

func (db *Database) MarkSessionSecondFactor(ctx context.Context, userID, sessionHash string) ([]string, error) {
	var ended []string
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET second_factor_at=now() WHERE user_id=$1 AND (token_hash=$2 OR parent_hash=$2)`,
			userID, sessionHash); err != nil {
			return err
		}
		var err error
		ended, err = signOutOtherSessionsTx(ctx, tx, userID, sessionHash)
		return err
	})
	return ended, err
}

var ErrSessionNotFound = errors.New("session not found")

func (db *Database) CreateHostSession(ctx context.Context, parentHash string, session NewSession) error {
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var platform string
		err := tx.QueryRowContext(ctx, `SELECT platform,second_factor_at IS NOT NULL,COALESCE(device_id,'') FROM sessions
			WHERE token_hash=$1 AND user_id=$2 AND client<>'host' AND expires_at>now() FOR UPDATE`, parentHash, session.UserID).
			Scan(&platform, &session.SecondFactor, &session.DeviceID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE parent_hash=$1`, parentHash); err != nil {
			return err
		}
		session.Platform, session.ParentHash, session.Client = platform, parentHash, SessionClientHost
		return insertRefreshSessionTx(ctx, tx, session)
	})
}
