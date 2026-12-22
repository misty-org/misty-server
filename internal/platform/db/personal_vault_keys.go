package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	MaxVaultCiphertextBytes = 1 << 20 // 1 MiB
	MaxVaultJSONBytes       = 65536
)

var (
	ErrVaultInvalid      = errors.New("invalid personal vault payload")
	ErrVaultConflict     = errors.New("personal vault revision conflict")
	ErrVaultNotFound     = errors.New("personal vault record not found")
	ErrVaultForbidden    = errors.New("personal vault access forbidden")
	ErrDeviceKeyRequired = errors.New("enrolled device key required")
	ErrDeviceKeyRevoked  = errors.New("device key has been revoked")

	validVaultBlobKinds = map[string]bool{
		"message":          true,
		"checkpoint":       true,
		"memory":           true,
		"bot_thread":       true,
		"bot_instructions": true,
	}
)

type AccountDeviceKey struct {
	DeviceID           string          `json:"device_id"`
	UserID             string          `json:"user_id"`
	PublicKeyJWK       json.RawMessage `json:"public_key_jwk"`
	KeyFingerprint     string          `json:"key_fingerprint"`
	EnrolledByDeviceID *string         `json:"enrolled_by_device_id,omitempty"`
	EnrolledAt         time.Time       `json:"enrolled_at"`
	RevokedAt          *time.Time      `json:"revoked_at,omitempty"`
}

type PutDeviceKeyInput struct {
	DeviceID           string
	PublicKeyJWK       json.RawMessage
	KeyFingerprint     string
	EnrolledByDeviceID string
}

type AccountRecoveryBundle struct {
	UserID               string          `json:"user_id"`
	Version              int             `json:"version"`
	WrappedKeyCiphertext []byte          `json:"wrapped_key_ciphertext"`
	KDFParams            json.RawMessage `json:"kdf_params"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

type PutRecoveryBundleInput struct {
	Version              int
	WrappedKeyCiphertext []byte
	KDFParams            json.RawMessage
}

func compactVaultJSONObject(raw json.RawMessage, allowEmpty bool) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if allowEmpty {
			return json.RawMessage("{}"), nil
		}
		return nil, ErrVaultInvalid
	}
	if len(trimmed) > MaxVaultJSONBytes {
		return nil, ErrVaultInvalid
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, ErrVaultInvalid
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return nil, ErrVaultInvalid
	}
	if buf.Len() > MaxVaultJSONBytes {
		return nil, ErrVaultInvalid
	}
	return json.RawMessage(buf.Bytes()), nil
}

func scanDeviceKey(scanner interface{ Scan(...any) error }) (*AccountDeviceKey, error) {
	var (
		k          AccountDeviceKey
		jwk        []byte
		enrolledBy sql.NullString
		revokedAt  sql.NullTime
	)
	if err := scanner.Scan(&k.DeviceID, &k.UserID, &jwk, &k.KeyFingerprint, &enrolledBy, &k.EnrolledAt, &revokedAt); err != nil {
		return nil, err
	}
	k.PublicKeyJWK = json.RawMessage(jwk)
	if enrolledBy.Valid && enrolledBy.String != "" {
		s := enrolledBy.String
		k.EnrolledByDeviceID = &s
	}
	if revokedAt.Valid {
		t := revokedAt.Time
		k.RevokedAt = &t
	}
	return &k, nil
}

func (db *Database) ListAccountDeviceKeys(ctx context.Context, userID string) ([]AccountDeviceKey, error) {
	out := []AccountDeviceKey{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT device_id, user_id, public_key_jwk, key_fingerprint, enrolled_by_device_id, enrolled_at, revoked_at
			FROM account_device_keys
			WHERE user_id = $1
			ORDER BY enrolled_at ASC, device_id ASC
		`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			k, err := scanDeviceKey(rows)
			if err != nil {
				return err
			}
			out = append(out, *k)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) UpsertAccountDeviceKey(ctx context.Context, userID string, in PutDeviceKeyInput) (*AccountDeviceKey, error) {
	deviceID := strings.ToLower(strings.TrimSpace(in.DeviceID))
	fp := strings.TrimSpace(in.KeyFingerprint)
	enrolledBy := strings.ToLower(strings.TrimSpace(in.EnrolledByDeviceID))
	if deviceID == "" || len(deviceID) > 128 || fp == "" || len(fp) > 256 {
		return nil, ErrVaultInvalid
	}
	jwk, err := compactVaultJSONObject(in.PublicKeyJWK, false)
	if err != nil {
		return nil, err
	}
	var out *AccountDeviceKey
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var existingOwner string
		var revokedAt sql.NullTime
		checkErr := tx.QueryRowContext(ctx, `
			SELECT user_id, revoked_at FROM account_device_keys WHERE device_id = $1
		`, deviceID).Scan(&existingOwner, &revokedAt)
		if checkErr == nil {
			if existingOwner != userID {
				return ErrVaultForbidden
			}
			if revokedAt.Valid {
				return ErrDeviceKeyRevoked
			}
		} else if !errors.Is(checkErr, sql.ErrNoRows) {
			return checkErr
		}
		var enrolledByArg any
		if enrolledBy != "" {
			enrolledByArg = enrolledBy
		}
		row := tx.QueryRowContext(ctx, `
			INSERT INTO account_device_keys (device_id, user_id, public_key_jwk, key_fingerprint, enrolled_by_device_id)
			VALUES ($1, $2, $3::jsonb, $4, $5)
			ON CONFLICT (device_id) DO UPDATE
			SET public_key_jwk = EXCLUDED.public_key_jwk,
				key_fingerprint = EXCLUDED.key_fingerprint,
				enrolled_by_device_id = COALESCE(EXCLUDED.enrolled_by_device_id, account_device_keys.enrolled_by_device_id)
			WHERE account_device_keys.user_id = $2 AND account_device_keys.revoked_at IS NULL
			RETURNING device_id, user_id, public_key_jwk, key_fingerprint, enrolled_by_device_id, enrolled_at, revoked_at
		`, deviceID, userID, []byte(jwk), fp, enrolledByArg)
		k, scanErr := scanDeviceKey(row)
		if errors.Is(scanErr, sql.ErrNoRows) {
			return ErrDeviceKeyRevoked
		}
		if scanErr != nil {
			return scanErr
		}
		out = k
		return nil
	})
	return out, err
}

func (db *Database) RevokeAccountDeviceKey(ctx context.Context, userID, deviceID string) (*AccountDeviceKey, error) {
	deviceID = strings.ToLower(strings.TrimSpace(deviceID))
	if deviceID == "" {
		return nil, ErrVaultInvalid
	}
	var out *AccountDeviceKey
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `
			UPDATE account_device_keys
			SET revoked_at = COALESCE(revoked_at, now())
			WHERE user_id = $1 AND device_id = $2
			RETURNING device_id, user_id, public_key_jwk, key_fingerprint, enrolled_by_device_id, enrolled_at, revoked_at
		`, userID, deviceID)
		k, err := scanDeviceKey(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVaultNotFound
		}
		if err != nil {
			return err
		}
		out = k
		return nil
	})
	return out, err
}

func requireActiveDeviceKeyTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) error {
	deviceID = strings.ToLower(strings.TrimSpace(deviceID))
	if deviceID == "" {
		return ErrDeviceKeyRequired
	}
	var revokedAt sql.NullTime
	err := tx.QueryRowContext(ctx, `
		SELECT revoked_at FROM account_device_keys WHERE user_id = $1 AND device_id = $2
	`, userID, deviceID).Scan(&revokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceKeyRequired
	}
	if err != nil {
		return err
	}
	if revokedAt.Valid {
		return ErrDeviceKeyRevoked
	}
	return nil
}

func (db *Database) GetAccountRecoveryBundle(ctx context.Context, userID string) (*AccountRecoveryBundle, error) {
	var out *AccountRecoveryBundle
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var (
			b   AccountRecoveryBundle
			kdf []byte
		)
		err := tx.QueryRowContext(ctx, `
			SELECT user_id, version, wrapped_key_ciphertext, kdf_params, updated_at
			FROM account_recovery_bundles
			WHERE user_id = $1
		`, userID).Scan(&b.UserID, &b.Version, &b.WrappedKeyCiphertext, &kdf, &b.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrVaultNotFound
		}
		if err != nil {
			return err
		}
		b.KDFParams = json.RawMessage(kdf)
		out = &b
		return nil
	})
	return out, err
}

func (db *Database) PutAccountRecoveryBundle(ctx context.Context, userID string, in PutRecoveryBundleInput) (*AccountRecoveryBundle, error) {
	if len(in.WrappedKeyCiphertext) == 0 || len(in.WrappedKeyCiphertext) > MaxVaultCiphertextBytes {
		return nil, ErrVaultInvalid
	}
	version := in.Version
	if version <= 0 {
		version = 1
	}
	kdf, err := compactVaultJSONObject(in.KDFParams, false)
	if err != nil {
		return nil, err
	}
	var out *AccountRecoveryBundle
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var (
			b      AccountRecoveryBundle
			kdfOut []byte
		)
		err := tx.QueryRowContext(ctx, `
			INSERT INTO account_recovery_bundles (user_id, version, wrapped_key_ciphertext, kdf_params)
			VALUES ($1, $2, $3, $4::jsonb)
			ON CONFLICT (user_id) DO UPDATE
			SET version = EXCLUDED.version,
				wrapped_key_ciphertext = EXCLUDED.wrapped_key_ciphertext,
				kdf_params = EXCLUDED.kdf_params,
				updated_at = now()
			RETURNING user_id, version, wrapped_key_ciphertext, kdf_params, updated_at
		`, userID, version, in.WrappedKeyCiphertext, []byte(kdf)).Scan(
			&b.UserID, &b.Version, &b.WrappedKeyCiphertext, &kdfOut, &b.UpdatedAt,
		)
		if err != nil {
			return err
		}
		b.KDFParams = json.RawMessage(kdfOut)
		out = &b
		return nil
	})
	return out, err
}
