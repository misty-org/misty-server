package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var (
	ErrDeviceLimit    = errors.New("device limit reached")
	ErrDeviceNotFound = errors.New("device not found")
	ErrDeviceMismatch = errors.New("the session belongs to another device")
	ErrDeviceRevoked  = errors.New("device has been revoked")

	devicePlatforms   = map[string]bool{"macos": true, "windows": true, "linux": true, "ios": true, "android": true}
	computerPlatforms = map[string]bool{"macos": true, "windows": true, "linux": true}
)

const (
	maxDeviceCapabilitiesBytes = 16 << 10
	maxDeviceCapabilityCLIs    = 32
	maxDeviceCapabilityWS      = 200
	maxDeviceCapabilityOps     = 128
)

type DeviceCLICapability struct {
	ID        string `json:"id"`
	Installed bool   `json:"installed"`
	SignedIn  bool   `json:"signed_in"`
	Version   string `json:"version,omitempty"`
}

type DeviceCapabilities struct {
	CLIs               []DeviceCLICapability `json:"clis,omitempty"`
	WorkspaceIDs       []string              `json:"workspace_ids,omitempty"`
	BrowserAvailable   bool                  `json:"browser_available"`
	CommandLockSupport bool                  `json:"command_lock_support"`
	BiometricStepUp    bool                  `json:"biometric_step_up"`
	MistyVersion       string                `json:"misty_version,omitempty"`
	SupportedOps       []string              `json:"supported_ops,omitempty"`
}

type AccountDevice struct {
	ID                  string          `json:"id"`
	Name                string          `json:"name"`
	Platform            string          `json:"platform"`
	RemoteControl       bool            `json:"remote_control"`
	Main                bool            `json:"main"`
	ConfirmedAt         *time.Time      `json:"confirmed_at,omitempty"`
	ConfirmedByDeviceID string          `json:"confirmed_by_device_id,omitempty"`
	UserPresentJKT      string          `json:"user_present_jkt,omitempty"`
	UserPresentJWK      json.RawMessage `json:"user_present_jwk,omitempty"`
	BackgroundJKT       string          `json:"background_jkt,omitempty"`
	BackgroundJWK       json.RawMessage `json:"background_jwk,omitempty"`
	Capabilities        json.RawMessage `json:"capabilities,omitempty"`
	RevokedAt           *time.Time      `json:"revoked_at,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
	LastSeenAt          time.Time       `json:"last_seen_at"`
}

const accountDeviceColumns = `device_id,name,platform,remote_control,is_main,confirmed_at,confirmed_by_device_id,
	user_present_jkt,user_present_jwk,background_jkt,background_jwk,capabilities,revoked_at,created_at,last_seen_at`

func scanAccountDevice(scanner interface{ Scan(...any) error }) (AccountDevice, error) {
	var (
		d                   AccountDevice
		confirmedAt         sql.NullTime
		revokedAt           sql.NullTime
		userPresentJWK      []byte
		backgroundJWK       []byte
		capabilitiesPayload []byte
	)
	if err := scanner.Scan(
		&d.ID, &d.Name, &d.Platform, &d.RemoteControl, &d.Main,
		&confirmedAt, &d.ConfirmedByDeviceID,
		&d.UserPresentJKT, &userPresentJWK,
		&d.BackgroundJKT, &backgroundJWK,
		&capabilitiesPayload, &revokedAt,
		&d.CreatedAt, &d.LastSeenAt,
	); err != nil {
		return AccountDevice{}, err
	}
	if confirmedAt.Valid {
		t := confirmedAt.Time.UTC()
		d.ConfirmedAt = &t
	}
	if revokedAt.Valid {
		t := revokedAt.Time.UTC()
		d.RevokedAt = &t
	}
	if len(userPresentJWK) > 0 && string(userPresentJWK) != "{}" {
		d.UserPresentJWK = json.RawMessage(userPresentJWK)
	}
	if len(backgroundJWK) > 0 && string(backgroundJWK) != "{}" {
		d.BackgroundJWK = json.RawMessage(backgroundJWK)
	}
	if len(capabilitiesPayload) > 0 {
		d.Capabilities = json.RawMessage(capabilitiesPayload)
	}
	return d, nil
}

func ValidAccountDevice(device AccountDevice) bool {
	return ValidDevice(Device{ID: device.ID, Name: device.Name}) && devicePlatforms[device.Platform]
}

func ValidateDeviceCapabilities(caps DeviceCapabilities) (json.RawMessage, error) {
	if len(caps.CLIs) > maxDeviceCapabilityCLIs ||
		len(caps.WorkspaceIDs) > maxDeviceCapabilityWS ||
		len(caps.SupportedOps) > maxDeviceCapabilityOps ||
		len(caps.MistyVersion) > 64 {
		return nil, ErrSpaceInvalid
	}
	for i := range caps.CLIs {
		caps.CLIs[i].ID = strings.TrimSpace(caps.CLIs[i].ID)
		caps.CLIs[i].Version = strings.TrimSpace(caps.CLIs[i].Version)
		if caps.CLIs[i].ID == "" || len(caps.CLIs[i].ID) > 64 || len(caps.CLIs[i].Version) > 64 {
			return nil, ErrSpaceInvalid
		}
	}
	for i, wsID := range caps.WorkspaceIDs {
		wsID = strings.TrimSpace(wsID)
		// Never store filesystem paths in workspace IDs.
		if wsID == "" || len(wsID) > 128 || strings.ContainsAny(wsID, `/\:`+"\x00") {
			return nil, ErrSpaceInvalid
		}
		caps.WorkspaceIDs[i] = wsID
	}
	for i, op := range caps.SupportedOps {
		op = strings.TrimSpace(op)
		if op == "" || len(op) > 128 {
			return nil, ErrSpaceInvalid
		}
		caps.SupportedOps[i] = op
	}
	caps.MistyVersion = strings.TrimSpace(caps.MistyVersion)
	raw, err := json.Marshal(caps)
	if err != nil || len(raw) > maxDeviceCapabilitiesBytes {
		return nil, ErrSpaceInvalid
	}
	return json.RawMessage(raw), nil
}

func (db *Database) HelloAccountDevice(ctx context.Context, userID, sessionID string, device AccountDevice) (AccountDevice, error) {
	if !ValidAccountDevice(device) || len(sessionID) > 128 {
		return AccountDevice{}, ErrSpaceInvalid
	}
	upJKT, upJWK, err := validateDeviceNamedKey(device.UserPresentJKT, device.UserPresentJWK, false)
	if err != nil {
		return AccountDevice{}, err
	}
	bgJKT, bgJWK, err := validateDeviceNamedKey(device.BackgroundJKT, device.BackgroundJWK, false)
	if err != nil {
		return AccountDevice{}, err
	}
	if upJKT != "" && bgJKT != "" && upJKT == bgJKT {
		return AccountDevice{}, ErrSpaceInvalid
	}
	capsJSON := []byte("{}")
	if len(device.Capabilities) > 0 && strings.TrimSpace(string(device.Capabilities)) != "" && string(device.Capabilities) != "null" {
		var parsed DeviceCapabilities
		dec := json.NewDecoder(strings.NewReader(string(device.Capabilities)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&parsed); err != nil {
			return AccountDevice{}, ErrSpaceInvalid
		}
		validated, err := ValidateDeviceCapabilities(parsed)
		if err != nil {
			return AccountDevice{}, err
		}
		capsJSON = validated
	}

	var stored AccountDevice
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		if err := checkSessionDeviceTx(ctx, tx, userID, sessionID, device.ID); err != nil {
			return err
		}
		var (
			known             bool
			existingConfirmed sql.NullTime
			existingRevoked   sql.NullTime
			existingUpJKT     string
			existingBgJKT     string
		)
		err := tx.QueryRowContext(ctx, `SELECT true, confirmed_at, revoked_at, user_present_jkt, background_jkt
			FROM account_devices WHERE user_id=$1 AND device_id=$2`,
			userID, device.ID).Scan(&known, &existingConfirmed, &existingRevoked, &existingUpJKT, &existingBgJKT)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if known && existingRevoked.Valid {
			return ErrDeviceRevoked
		}
		if known && existingConfirmed.Valid {
			if existingUpJKT != "" && upJKT != "" && existingUpJKT != upJKT {
				return ErrDeviceMismatch
			}
			if existingBgJKT != "" && bgJKT != "" && existingBgJKT != bgJKT {
				return ErrDeviceMismatch
			}
			if (upJKT != "" && existingBgJKT != "" && upJKT == existingBgJKT) ||
				(bgJKT != "" && existingUpJKT != "" && bgJKT == existingUpJKT) {
				return ErrSpaceInvalid
			}
		}
		if !known {
			limits, _, err := accountControlsTx(ctx, tx, userID)
			if err != nil {
				return err
			}
			if limits.Devices != nil {
				var count int64
				if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM account_devices WHERE user_id=$1 AND revoked_at IS NULL`, userID).Scan(&count); err != nil {
					return err
				}
				if count >= *limits.Devices {
					return ErrDeviceLimit
				}
			}
		}
		var hasConfirmed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_devices WHERE user_id=$1 AND confirmed_at IS NOT NULL AND revoked_at IS NULL)`,
			userID).Scan(&hasConfirmed); err != nil {
			return err
		}
		if err := bindSessionDeviceTx(ctx, tx, userID, sessionID, device.ID); err != nil {
			return err
		}
		root, err := rootSessionIDTx(ctx, tx, userID, sessionID)
		if err != nil {
			return err
		}
		// The first device is confirmed by the database's clock. A sign-in from before that moment is trusted, so with the
		// server's clock running ahead a second device would be let in without anybody confirming it.
		stored, err = scanAccountDevice(tx.QueryRowContext(ctx, `INSERT INTO account_devices(
				user_id,device_id,name,platform,session_id,confirmed_at,user_present_jkt,user_present_jwk,background_jkt,background_jwk,capabilities
			)
			VALUES($1,$2,$3,$4,$5,CASE WHEN $6 THEN now() END,$7,$8,$9,$10,$11)
			ON CONFLICT(user_id,device_id) DO UPDATE SET
				name=EXCLUDED.name,
				platform=EXCLUDED.platform,
				session_id=EXCLUDED.session_id,
				confirmed_at=COALESCE(account_devices.confirmed_at,EXCLUDED.confirmed_at),
				user_present_jkt=CASE WHEN account_devices.confirmed_at IS NOT NULL AND account_devices.user_present_jkt<>'' THEN account_devices.user_present_jkt WHEN EXCLUDED.user_present_jkt<>'' THEN EXCLUDED.user_present_jkt ELSE account_devices.user_present_jkt END,
				user_present_jwk=CASE WHEN account_devices.confirmed_at IS NOT NULL AND account_devices.user_present_jkt<>'' THEN account_devices.user_present_jwk WHEN EXCLUDED.user_present_jkt<>'' THEN EXCLUDED.user_present_jwk ELSE account_devices.user_present_jwk END,
				background_jkt=CASE WHEN account_devices.confirmed_at IS NOT NULL AND account_devices.background_jkt<>'' THEN account_devices.background_jkt WHEN EXCLUDED.background_jkt<>'' THEN EXCLUDED.background_jkt ELSE account_devices.background_jkt END,
				background_jwk=CASE WHEN account_devices.confirmed_at IS NOT NULL AND account_devices.background_jkt<>'' THEN account_devices.background_jwk WHEN EXCLUDED.background_jkt<>'' THEN EXCLUDED.background_jwk ELSE account_devices.background_jwk END,
				capabilities=CASE
					WHEN EXCLUDED.capabilities<>'{}'::jsonb AND (
						CASE WHEN COALESCE(EXCLUDED.capabilities->>'updated_at_ms','') ~ '^[0-9]+$' THEN (EXCLUDED.capabilities->>'updated_at_ms')::bigint ELSE 0 END
						>=
						CASE WHEN COALESCE(account_devices.capabilities->>'updated_at_ms','') ~ '^[0-9]+$' THEN (account_devices.capabilities->>'updated_at_ms')::bigint ELSE 0 END
					) THEN EXCLUDED.capabilities
					ELSE account_devices.capabilities
				END,
				last_seen_at=now()
			RETURNING `+accountDeviceColumns,
			userID, device.ID, device.Name, device.Platform, root, !hasConfirmed,
			upJKT, string(upJWK), bgJKT, string(bgJWK), string(capsJSON)))
		if err != nil {
			return err
		}
		if stored.ConfirmedAt != nil && sessionID != "" {
			if err := markDeviceSessionsConfirmedTx(ctx, tx, userID, device.ID, sessionID); err != nil {
				return err
			}
		}
		return nil
	})
	return stored, err
}

func (db *Database) AccountDevices(ctx context.Context, userID string) ([]AccountDevice, error) {
	out := []AccountDevice{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+accountDeviceColumns+`
			FROM account_devices WHERE user_id=$1 AND revoked_at IS NULL ORDER BY created_at,device_id`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			device, err := scanAccountDevice(rows)
			if err != nil {
				return err
			}
			out = append(out, device)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpdateAccountDeviceCapabilities(ctx context.Context, userID, deviceID string, caps DeviceCapabilities) (AccountDevice, error) {
	if !ValidDeviceID(deviceID) {
		return AccountDevice{}, ErrSpaceInvalid
	}
	raw, err := ValidateDeviceCapabilities(caps)
	if err != nil {
		return AccountDevice{}, err
	}
	var stored AccountDevice
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		stored, err = scanAccountDevice(tx.QueryRowContext(ctx, `UPDATE account_devices
			SET capabilities=$3, last_seen_at=now()
			WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NULL
			RETURNING `+accountDeviceColumns, userID, deviceID, string(raw)))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		return err
	})
	return stored, err
}

type RemovedDevice struct {
	SessionID string
	SignedOut bool
}

func (db *Database) RemoveAccountDevice(ctx context.Context, userID, deviceID string) (RemovedDevice, error) {
	res, err := db.RemoveDevice(ctx, userID, "", deviceID, "")
	if err != nil {
		return RemovedDevice{}, err
	}
	return RemovedDevice{SessionID: res.SessionID, SignedOut: res.SignedOut}, nil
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
		var err error
		stored, err = scanAccountDevice(tx.QueryRowContext(ctx, `UPDATE account_devices
			SET remote_control=$3
			WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NULL
			RETURNING `+accountDeviceColumns, userID, deviceID, enabled))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		return err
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
		err := tx.QueryRowContext(ctx, `SELECT platform FROM account_devices WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NULL`,
			userID, deviceID).Scan(&platform)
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
		stored, err = scanAccountDevice(tx.QueryRowContext(ctx, `UPDATE account_devices SET is_main=true
			WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NULL
			RETURNING `+accountDeviceColumns, userID, deviceID))
		return err
	})
	return stored, err
}

func (db *Database) RenameAccountDevice(ctx context.Context, userID, deviceID, name string) (AccountDevice, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > 64 {
		return AccountDevice{}, ErrSpaceInvalid
	}
	var stored AccountDevice
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		stored, err = scanAccountDevice(tx.QueryRowContext(ctx, `UPDATE account_devices SET name=$3
			WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NULL
			RETURNING `+accountDeviceColumns, userID, deviceID, trimmed))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		return err
	})
	return stored, err
}
