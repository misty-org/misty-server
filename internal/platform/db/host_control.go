package db

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
)

const (
	HostControlChannel = "misty_host_control"
	HostControlLimit   = 7999
	PresenceHost       = "host"
	PresenceApp        = "app"
)

var ErrHostControlTooLarge = errors.New("the relayed frame is larger than a notification holds")

type HostTarget struct {
	Known         bool
	RemoteControl bool
	Connections   []string
}

type DeviceLeft struct {
	UserID   string
	DeviceID string
	Role     string
	LastHost bool
}

type DeviceOnline struct {
	App  bool
	Host bool
}

func (db *Database) EnterDevicePresence(ctx context.Context, userID, deviceID, connectionID, role string) (bool, error) {
	if !ValidDeviceID(deviceID) || connectionID == "" || (role != PresenceHost && role != PresenceApp) {
		return false, ErrSpaceInvalid
	}
	instance := ConnectionInstance(connectionID)
	if instance == "" {
		return false, ErrSpaceInvalid
	}
	first := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if role == PresenceHost {
			if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM device_presence
				WHERE user_id=$1 AND device_id=$2 AND role='host')`, userID, deviceID).Scan(&first); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO device_presence(connection_id,instance_id,user_id,device_id,role)
			VALUES($1,$2,$3,$4,$5) ON CONFLICT(connection_id) DO UPDATE SET user_id=EXCLUDED.user_id,
			device_id=EXCLUDED.device_id,role=EXCLUDED.role`, connectionID, instance, userID, deviceID, role)
		return err
	})
	return first, err
}

func (db *Database) LeaveDevicePresence(ctx context.Context, connectionID string) (DeviceLeft, bool, error) {
	var left DeviceLeft
	found := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `DELETE FROM device_presence WHERE connection_id=$1 RETURNING user_id,device_id,role`,
			connectionID).Scan(&left.UserID, &left.DeviceID, &left.Role)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		return lastHostTx(ctx, tx, &left)
	})
	return left, found, err
}

func lastHostTx(ctx context.Context, tx *sql.Tx, left *DeviceLeft) error {
	if left.Role != PresenceHost {
		return nil
	}
	return tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM device_presence
		WHERE user_id=$1 AND device_id=$2 AND role='host')`, left.UserID, left.DeviceID).Scan(&left.LastHost)
}

func (db *Database) ClearDeadDevicePresence(ctx context.Context, ownInstance string) ([]DeviceLeft, error) {
	cleared := []DeviceLeft{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT instance_id FROM device_presence WHERE instance_id<>$1 ORDER BY instance_id`,
			ownInstance)
		if err != nil {
			return err
		}
		instances := []string{}
		for rows.Next() {
			var instance string
			if err := rows.Scan(&instance); err != nil {
				rows.Close()
				return err
			}
			instances = append(instances, instance)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, instance := range instances {
			var gone bool
			if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtext($1))`,
				RealtimeInstanceLock(instance)).Scan(&gone); err != nil {
				return err
			}
			if !gone {
				continue
			}
			left, err := clearInstancePresenceTx(ctx, tx, instance)
			if err != nil {
				return err
			}
			cleared = append(cleared, left...)
		}
		return nil
	})
	return cleared, err
}

func clearInstancePresenceTx(ctx context.Context, tx *sql.Tx, instance string) ([]DeviceLeft, error) {
	rows, err := tx.QueryContext(ctx, `DELETE FROM device_presence WHERE instance_id=$1 RETURNING user_id,device_id,role`, instance)
	if err != nil {
		return nil, err
	}
	removed := []DeviceLeft{}
	for rows.Next() {
		var left DeviceLeft
		if err := rows.Scan(&left.UserID, &left.DeviceID, &left.Role); err != nil {
			rows.Close()
			return nil, err
		}
		removed = append(removed, left)
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []DeviceLeft{}
	for _, left := range removed {
		key := left.UserID + "\x00" + left.DeviceID + "\x00" + left.Role
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := lastHostTx(ctx, tx, &left); err != nil {
			return nil, err
		}
		out = append(out, left)
	}
	return out, nil
}

func (db *Database) HostControlTarget(ctx context.Context, userID, deviceID string) (HostTarget, error) {
	target := HostTarget{Connections: []string{}}
	if !ValidDeviceID(deviceID) {
		return target, nil
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT remote_control FROM account_devices WHERE user_id=$1 AND device_id=$2`,
			userID, deviceID).Scan(&target.RemoteControl)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		target.Known = true
		rows, err := tx.QueryContext(ctx, `SELECT connection_id FROM device_presence
			WHERE user_id=$1 AND device_id=$2 AND role='host' ORDER BY connected_at DESC, connection_id`, userID, deviceID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var connection string
			if err := rows.Scan(&connection); err != nil {
				return err
			}
			target.Connections = append(target.Connections, connection)
		}
		return rows.Err()
	})
	return target, err
}

func (db *Database) DevicesOnline(ctx context.Context, userID string) (map[string]DeviceOnline, error) {
	online := map[string]DeviceOnline{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT device_id,bool_or(role='app'),bool_or(role='host')
			FROM device_presence WHERE user_id=$1 GROUP BY device_id`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var device string
			var state DeviceOnline
			if err := rows.Scan(&device, &state.App, &state.Host); err != nil {
				return err
			}
			online[device] = state
		}
		return rows.Err()
	})
	return online, err
}

func (db *Database) NotifyHostControl(ctx context.Context, payload []byte) error {
	if len(payload) > HostControlLimit {
		return ErrHostControlTooLarge
	}
	_, err := db.Conn.ExecContext(ctx, `SELECT pg_notify($1,$2)`, HostControlChannel, string(payload))
	return err
}

const realtimeInstancePrefix = "misty-realtime:"

func ConnectionInstance(connectionID string) string {
	instance, _, found := strings.Cut(connectionID, ".")
	if !found {
		return ""
	}
	return instance
}

func RealtimeInstanceLock(instance string) string {
	return realtimeInstancePrefix + instance
}
