package db

import (
	"context"
	"database/sql"
	"errors"
)

func (db *Database) SessionDevice(ctx context.Context, userID, sessionHash string) (string, error) {
	if userID == "" || sessionHash == "" {
		return "", nil
	}
	var device string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(device_id,'') FROM sessions
			WHERE token_hash=$1 AND user_id=$2 AND expires_at>now()`, sessionHash, userID).Scan(&device)
		if errors.Is(err, sql.ErrNoRows) {
			device = ""
			return nil
		}
		return err
	})
	return device, err
}

func checkSessionDeviceTx(ctx context.Context, tx *sql.Tx, userID, sessionID, deviceID string) error {
	if sessionID == "" {
		return nil
	}
	var bound sql.NullString
	var key string
	err := tx.QueryRowContext(ctx, `SELECT s.device_id,COALESCE(p.dpop_jkt,s.dpop_jkt) FROM sessions s
		LEFT JOIN sessions p ON p.token_hash=s.parent_hash
		WHERE s.user_id=$1 AND misty_session_public_id(s.token_hash)=$2 FOR UPDATE OF s`, userID, sessionID).Scan(&bound, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSessionNotFound
	}
	if err != nil {
		return err
	}
	if bound.Valid {
		if bound.String != deviceID {
			return ErrDeviceMismatch
		}
		return nil
	}
	held, err := deviceHeldByAnotherKeyTx(ctx, tx, userID, deviceID, key)
	if err != nil {
		return err
	}
	if held {
		return ErrDeviceMismatch
	}
	return nil
}

func deviceHeldByAnotherKeyTx(ctx context.Context, tx *sql.Tx, userID, deviceID, key string) (bool, error) {
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions s LEFT JOIN sessions p ON p.token_hash=s.parent_hash
		WHERE s.user_id=$1 AND s.device_id=$2 AND s.expires_at>now() AND COALESCE(p.dpop_jkt,s.dpop_jkt)<>$3)`,
		userID, deviceID, key).Scan(&held)
	return held, err
}

func (db *Database) RealtimeSessionDevice(ctx context.Context, userID, sessionID string) (string, string, error) {
	if userID == "" || sessionID == "" {
		return "", "", nil
	}
	var device, client string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(device_id,''),client FROM sessions
			WHERE user_id=$1 AND misty_session_public_id(token_hash)=$2 AND expires_at>now()`, userID, sessionID).Scan(&device, &client)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		return err
	})
	return device, client, err
}

// RealtimeSessionConfirmed is SessionDeviceConfirmed for a session known by its public ID.
func (db *Database) RealtimeSessionConfirmed(ctx context.Context, userID, sessionID string) (bool, error) {
	if userID == "" || sessionID == "" {
		return false, nil
	}
	var hash string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT token_hash FROM sessions
			WHERE user_id=$1 AND misty_session_public_id(token_hash)=$2 AND expires_at>now()`, userID, sessionID).Scan(&hash)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return db.SessionDeviceConfirmed(ctx, userID, hash)
}

func bindSessionDeviceTx(ctx context.Context, tx *sql.Tx, userID, sessionID, deviceID string) error {
	if sessionID == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE sessions SET device_id=$3
		WHERE device_id IS NULL AND (
			(user_id=$1 AND misty_session_public_id(token_hash)=$2)
			OR parent_hash IN (SELECT token_hash FROM sessions WHERE user_id=$1 AND misty_session_public_id(token_hash)=$2))`,
		userID, sessionID, deviceID)
	return err
}
