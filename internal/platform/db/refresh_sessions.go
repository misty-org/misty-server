package db

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
)

const (
	SessionClientDesktop = "desktop"
	SessionClientPhone   = "phone"
	SessionClientWeb     = "web"
	SessionClientCLI     = "cli"
	SessionClientHost    = "host"
)

var sessionPlatforms = map[string]bool{"": true, "macos": true, "windows": true, "linux": true, "ios": true, "android": true, "web": true}

func ValidSessionPlatform(platform string) bool { return sessionPlatforms[platform] }

type NewSession struct {
	SessionHash  string
	RefreshHash  string
	UserID       string
	JKT          string
	Name         string
	Client       string
	Platform     string
	AppVersion   string
	DeviceID     string
	SecondFactor bool
	ParentHash   string
	Expires      time.Time
}

func (db *Database) CreateRefreshSession(ctx context.Context, sessionHash, refreshHash, userID, jkt string, expires time.Time) error {
	return db.WithRLSContext(ctx, sessionCreateRLSSettings(sessionHash, userID), func(tx *sql.Tx) error {
		return insertRefreshSessionTx(ctx, tx, NewSession{SessionHash: sessionHash, RefreshHash: refreshHash, UserID: userID,
			JKT: jkt, Client: SessionClientDesktop, Expires: expires})
	})
}

func (db *Database) CreateBoundSession(ctx context.Context, session NewSession, alerts SignInAlerts) error {
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := insertRefreshSessionTx(ctx, tx, session); err != nil {
			return err
		}
		return recordSignInKeyTx(ctx, tx, session, alerts)
	})
}

var ErrAccountNotActive = errors.New("account is not active")

func insertRefreshSessionTx(ctx context.Context, tx *sql.Tx, session NewSession) error {
	var secondFactor any
	if session.SecondFactor {
		secondFactor = time.Now()
	}
	var parent any
	if session.ParentHash != "" {
		parent = session.ParentHash
	}
	var device any
	if session.DeviceID != "" {
		if !ValidDeviceID(session.DeviceID) {
			return ErrSpaceInvalid
		}
		device = session.DeviceID
		if session.ParentHash == "" {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+session.UserID); err != nil {
				return err
			}
			held, err := deviceHeldByAnotherKeyTx(ctx, tx, session.UserID, session.DeviceID, session.JKT)
			if err != nil {
				return err
			}
			if held {
				return ErrDeviceMismatch
			}
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO sessions(token_hash, refresh_hash, user_id, expires_at, name, dpop_jkt, client,
   platform, app_version, second_factor_at, parent_hash, device_id)
   SELECT $1,$2,id,$4,$5,$6,$7,$8,$9,$10,$11,$12 FROM users WHERE id=$3 AND lifecycle_state='active'`,
		session.SessionHash, session.RefreshHash, session.UserID, session.Expires, session.Name, session.JKT, session.Client,
		session.Platform, session.AppVersion, secondFactor, parent, device)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return ErrAccountNotActive
	}
	return err
}

const RefreshRotationGrace = 2 * time.Minute

type RefreshOutcome int

const (
	RefreshUnknown RefreshOutcome = iota
	RefreshRotated
	RefreshReused
	RefreshExpired
)

func (db *Database) RotateRefreshSession(ctx context.Context, sessionHash, oldHash, userID, jkt string, alerts SignInAlerts,
	mint func(absolute time.Time) (string, error)) (RefreshOutcome, error) {
	outcome := RefreshUnknown
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var current, owner, boundKey, name, platform string
		var previous sql.NullString
		var rotatedAt sql.NullTime
		var expires, lastUsed time.Time
		err := tx.QueryRowContext(ctx, `SELECT refresh_hash,previous_refresh_hash,refresh_rotated_at,user_id,expires_at,last_used_at,
   dpop_jkt,name,platform FROM sessions WHERE token_hash=$1 AND refresh_hash IS NOT NULL FOR UPDATE`, sessionHash).
			Scan(&current, &previous, &rotatedAt, &owner, &expires, &lastUsed, &boundKey, &name, &platform)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(boundKey), []byte(jkt)) != 1 || owner != userID {
			return nil
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT lifecycle_state='active' FROM users WHERE id=$1`, owner).Scan(&active); err != nil {
			return err
		}
		now := time.Now()
		if !active || !expires.After(now) || now.Sub(lastUsed) >= accounts.SessionIdleTTL {
			outcome = RefreshExpired
			_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=$1 OR parent_hash=$1`, sessionHash)
			return err
		}
		matchesCurrent := subtle.ConstantTimeCompare([]byte(current), []byte(oldHash)) == 1
		withinGrace := previous.Valid && rotatedAt.Valid &&
			subtle.ConstantTimeCompare([]byte(previous.String), []byte(oldHash)) == 1 &&
			now.Sub(rotatedAt.Time) <= RefreshRotationGrace
		if !matchesCurrent && !withinGrace {
			outcome = RefreshReused
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=$1 OR parent_hash=$1`, sessionHash); err != nil {
				return err
			}
			return securityAlertTx(ctx, tx, owner, EmailSessionRevoked, sessionHash, name, platform, alerts)
		}
		newHash, err := mint(expires)
		if err != nil {
			return err
		}
		if matchesCurrent {
			_, err = tx.ExecContext(ctx, `UPDATE sessions SET refresh_hash=$2, previous_refresh_hash=$3, refresh_rotated_at=$4, last_used_at=$4
   WHERE token_hash=$1`, sessionHash, newHash, current, now)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE sessions SET refresh_hash=$2, previous_refresh_hash=$3, last_used_at=now()
   WHERE token_hash=$1`, sessionHash, newHash, current)
		}
		if err == nil {
			outcome = RefreshRotated
		}
		return err
	})
	if err != nil {
		return RefreshUnknown, err
	}
	return outcome, nil
}

func (db *Database) AccountSessionActive(ctx context.Context, sessionHash, userID string) (bool, error) {
	active := false
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions s JOIN users u ON u.id=s.user_id
   WHERE s.token_hash=$1 AND s.user_id=$2 AND s.expires_at>clock_timestamp()
   AND s.last_used_at>clock_timestamp()-make_interval(secs => $3) AND u.lifecycle_state='active')`,
			sessionHash, userID, accounts.SessionIdleTTL.Seconds()).Scan(&active)
	})
	return active, err
}
