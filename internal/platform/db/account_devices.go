package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	ErrDeviceLimit    = errors.New("device limit reached")
	ErrDeviceNotFound = errors.New("device not found")
	ErrDeviceMismatch = errors.New("the session belongs to another device")

	devicePlatforms = map[string]bool{"macos": true, "windows": true, "linux": true, "ios": true, "android": true}
)

type AccountDevice struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Platform      string    `json:"platform"`
	RemoteControl bool      `json:"remote_control"`
	Main          bool      `json:"main"`
	CreatedAt     time.Time `json:"created_at"`
	LastSeenAt    time.Time `json:"last_seen_at"`
}

var computerPlatforms = map[string]bool{"macos": true, "windows": true, "linux": true}

func ValidAccountDevice(device AccountDevice) bool {
	return ValidDevice(Device{ID: device.ID, Name: device.Name}) && devicePlatforms[device.Platform]
}

func (db *Database) HelloAccountDevice(ctx context.Context, userID, sessionID string, device AccountDevice) (AccountDevice, error) {
	if !ValidAccountDevice(device) || len(sessionID) > 128 {
		return AccountDevice{}, ErrSpaceInvalid
	}
	var stored AccountDevice
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		if err := checkSessionDeviceTx(ctx, tx, userID, sessionID, device.ID); err != nil {
			return err
		}
		var known bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_devices WHERE user_id=$1 AND device_id=$2)`,
			userID, device.ID).Scan(&known); err != nil {
			return err
		}
		if !known {
			limits, _, err := accountControlsTx(ctx, tx, userID)
			if err != nil {
				return err
			}
			if limits.Devices != nil {
				var count int64
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM account_devices WHERE user_id=$1`, userID).Scan(&count); err != nil {
					return err
				}
				if count >= *limits.Devices {
					return ErrDeviceLimit
				}
			}
		}
		if err := bindSessionDeviceTx(ctx, tx, userID, sessionID, device.ID); err != nil {
			return err
		}
		root, err := rootSessionIDTx(ctx, tx, userID, sessionID)
		if err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `INSERT INTO account_devices(user_id,device_id,name,platform,session_id)
			VALUES($1,$2,$3,$4,$5)
			ON CONFLICT(user_id,device_id) DO UPDATE SET name=EXCLUDED.name,platform=EXCLUDED.platform,
			session_id=EXCLUDED.session_id,last_seen_at=now()
			RETURNING device_id,name,platform,remote_control,is_main,created_at,last_seen_at`,
			userID, device.ID, device.Name, device.Platform, root).
			Scan(&stored.ID, &stored.Name, &stored.Platform, &stored.RemoteControl, &stored.Main, &stored.CreatedAt, &stored.LastSeenAt)
	})
	return stored, err
}

func (db *Database) AccountDevices(ctx context.Context, userID string) ([]AccountDevice, error) {
	out := []AccountDevice{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT device_id,name,platform,remote_control,is_main,created_at,last_seen_at
			FROM account_devices WHERE user_id=$1 ORDER BY created_at,device_id`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var device AccountDevice
			if err := rows.Scan(&device.ID, &device.Name, &device.Platform, &device.RemoteControl, &device.Main, &device.CreatedAt, &device.LastSeenAt); err != nil {
				return err
			}
			out = append(out, device)
		}
		return rows.Err()
	})
	return out, err
}

type RemovedDevice struct {
	SessionID string
	SignedOut bool
}

func (db *Database) RemoveAccountDevice(ctx context.Context, userID, deviceID string) (RemovedDevice, error) {
	var removed RemovedDevice
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `DELETE FROM account_devices WHERE user_id=$1 AND device_id=$2 RETURNING session_id`,
			userID, deviceID).Scan(&removed.SessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE account_device_keys
			SET revoked_at = COALESCE(revoked_at, now())
			WHERE user_id = $1 AND device_id = $2
		`, userID, deviceID); err != nil {
			return err
		}
		removed.SignedOut, err = signOutAccountSessionTx(ctx, tx, userID, removed.SessionID)
		return err
	})
	return removed, err
}

func rootSessionIDTx(ctx context.Context, tx *sql.Tx, userID, sessionID string) (string, error) {
	if sessionID == "" {
		return "", nil
	}
	var root string
	err := tx.QueryRowContext(ctx, `SELECT misty_session_public_id(COALESCE(s.parent_hash,s.token_hash)) FROM sessions s
		WHERE s.user_id=$1 AND misty_session_public_id(s.token_hash)=$2`, userID, sessionID).Scan(&root)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSessionNotFound
	}
	return root, err
}

func (db *Database) SetDeviceRemoteControl(ctx context.Context, userID, deviceID string, enabled bool) (AccountDevice, error) {
	var stored AccountDevice
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `UPDATE account_devices d SET remote_control=$3,
			is_main=d.is_main OR ($3 AND NOT EXISTS(SELECT 1 FROM account_devices m WHERE m.user_id=$1 AND m.is_main))
			WHERE d.user_id=$1 AND d.device_id=$2
			RETURNING device_id,name,platform,remote_control,is_main,created_at,last_seen_at`, userID, deviceID, enabled).
			Scan(&stored.ID, &stored.Name, &stored.Platform, &stored.RemoteControl, &stored.Main, &stored.CreatedAt, &stored.LastSeenAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		if err != nil {
			return err
		}
		return nil
	})
	return stored, err
}

func (db *Database) SetMainAccountDevice(ctx context.Context, userID, deviceID string) (AccountDevice, error) {
	var stored AccountDevice
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		var platform string
		err := tx.QueryRowContext(ctx, `SELECT platform FROM account_devices WHERE user_id=$1 AND device_id=$2`, userID, deviceID).Scan(&platform)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		if err != nil {
			return err
		}
		if !computerPlatforms[platform] {
			return ErrSpaceInvalid
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_devices SET is_main=false WHERE user_id=$1 AND is_main AND device_id<>$2`,
			userID, deviceID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `UPDATE account_devices SET is_main=true WHERE user_id=$1 AND device_id=$2
			RETURNING device_id,name,platform,remote_control,is_main,created_at,last_seen_at`, userID, deviceID).
			Scan(&stored.ID, &stored.Name, &stored.Platform, &stored.RemoteControl, &stored.Main, &stored.CreatedAt, &stored.LastSeenAt)
	})
	return stored, err
}
