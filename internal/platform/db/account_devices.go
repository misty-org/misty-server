package db

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"time"
)

var (
	ErrDeviceLimit    = errors.New("device limit reached")
	ErrDeviceNotFound = errors.New("device not found")

	deviceEndpointIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	devicePlatforms         = map[string]bool{"macos": true, "windows": true, "linux": true}
)

type AccountDevice struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Platform   string    `json:"platform"`
	EndpointID string    `json:"endpoint_id"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

func ValidAccountDevice(device AccountDevice) bool {
	return ValidDevice(Device{ID: device.ID, Name: device.Name}) &&
		devicePlatforms[device.Platform] && deviceEndpointIDPattern.MatchString(device.EndpointID)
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
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_devices WHERE user_id=$1 AND endpoint_id=$2 AND device_id<>$3`,
			userID, device.EndpointID, device.ID); err != nil {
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
		return tx.QueryRowContext(ctx, `INSERT INTO account_devices(user_id,device_id,name,platform,endpoint_id,session_id)
			VALUES($1,$2,$3,$4,$5,$6)
			ON CONFLICT(user_id,device_id) DO UPDATE SET name=EXCLUDED.name,platform=EXCLUDED.platform,
			endpoint_id=EXCLUDED.endpoint_id,session_id=EXCLUDED.session_id,last_seen_at=now()
			RETURNING device_id,name,platform,endpoint_id,created_at,last_seen_at`,
			userID, device.ID, device.Name, device.Platform, device.EndpointID, sessionID).
			Scan(&stored.ID, &stored.Name, &stored.Platform, &stored.EndpointID, &stored.CreatedAt, &stored.LastSeenAt)
	})
	return stored, err
}

func (db *Database) AccountDevices(ctx context.Context, userID string) ([]AccountDevice, error) {
	out := []AccountDevice{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT device_id,name,platform,endpoint_id,created_at,last_seen_at
			FROM account_devices WHERE user_id=$1 ORDER BY created_at,device_id`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var device AccountDevice
			if err := rows.Scan(&device.ID, &device.Name, &device.Platform, &device.EndpointID, &device.CreatedAt, &device.LastSeenAt); err != nil {
				return err
			}
			out = append(out, device)
		}
		return rows.Err()
	})
	return out, err
}

type RemovedDevice struct {
	SessionID  string
	SignedOut  bool
	EndpointID string
}

func (db *Database) RemoveAccountDevice(ctx context.Context, userID, deviceID string) (RemovedDevice, error) {
	var removed RemovedDevice
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `DELETE FROM account_devices WHERE user_id=$1 AND device_id=$2 RETURNING session_id,endpoint_id`,
			userID, deviceID).Scan(&removed.SessionID, &removed.EndpointID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		if err != nil {
			return err
		}
		removed.SignedOut, err = signOutAccountSessionTx(ctx, tx, userID, removed.SessionID)
		return err
	})
	return removed, err
}

func (db *Database) RelayEndpointAllowed(ctx context.Context, endpointID string) (bool, error) {
	if !deviceEndpointIDPattern.MatchString(endpointID) {
		return false, nil
	}
	var allowed bool
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_devices d
			JOIN users u ON u.id=d.user_id AND u.lifecycle_state='active'
			LEFT JOIN account_controls c ON c.user_id=d.user_id
			WHERE d.endpoint_id=$1 AND c.suspended_at IS NULL)`, endpointID).Scan(&allowed)
	})
	return allowed, err
}
