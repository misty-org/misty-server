package db

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	DeviceConfirmationTTL         = 15 * time.Minute
	DeviceConfirmationMaxAttempts = 5
	AccountRecoveryWait           = 24 * time.Hour

	AccountTopicDeviceConfirmationRequested = "security.device_confirmation_requested"
	AccountTopicDeviceConfirmed             = "security.device_confirmed"
	AccountTopicDeviceRevoked               = "security.device_revoked"
	AccountTopicStopAllBots                 = "security.stop_all_bots"
	AccountTopicRecoveryStarted             = "security.recovery_started"
	AccountTopicRecoveryCompleted           = "security.recovery_completed"
	AccountTopicRecoveryCanceled            = "security.recovery_canceled"

	deviceConfirmAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	ErrDeviceConfirmationRequired = errors.New("device confirmation required")
	ErrConfirmationNotFound       = errors.New("device confirmation not found")
	ErrConfirmationExpired        = errors.New("device confirmation expired")
	ErrConfirmationLocked         = errors.New("too many wrong confirmation codes")
	ErrConfirmationInvalidCode    = errors.New("wrong confirmation code")
	ErrInvalidSignedRecord        = errors.New("invalid signed record")
	ErrRecoveryNotFound           = errors.New("account recovery request not found")
	ErrRecoveryNotReady           = errors.New("account recovery wait period has not elapsed")
	ErrRecoveryConflict           = errors.New("an account recovery request is already waiting")
	ErrInvalidBackupCode          = errors.New("invalid backup code")
)

type DeviceKeyPairInput struct {
	DeviceID       string          `json:"device_id"`
	Name           string          `json:"name"`
	Platform       string          `json:"platform"`
	UserPresentJKT string          `json:"user_present_jkt"`
	UserPresentJWK json.RawMessage `json:"user_present_jwk"`
	BackgroundJKT  string          `json:"background_jkt,omitempty"`
	BackgroundJWK  json.RawMessage `json:"background_jwk,omitempty"`
}

type DeviceConfirmation struct {
	ID                  string          `json:"id"`
	UserID              string          `json:"user_id"`
	TargetDeviceID      string          `json:"target_device_id"`
	TargetName          string          `json:"target_name"`
	TargetPlatform      string          `json:"target_platform"`
	UserPresentJKT      string          `json:"user_present_jkt"`
	UserPresentJWK      json.RawMessage `json:"user_present_jwk"`
	BackgroundJKT       string          `json:"background_jkt,omitempty"`
	BackgroundJWK       json.RawMessage `json:"background_jwk,omitempty"`
	State               string          `json:"state"`
	ConfirmedByDeviceID string          `json:"confirmed_by_device_id,omitempty"`
	SignedNote          string          `json:"signed_note,omitempty"`
	Attempts            int             `json:"attempts"`
	ExpiresAt           time.Time       `json:"expires_at"`
	ConfirmedAt         *time.Time      `json:"confirmed_at,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
}

type DeviceTrustLoginResult struct {
	Confirmed    bool                `json:"confirmed"`
	Confirmation *DeviceConfirmation `json:"confirmation,omitempty"`
	ShortCode    string              `json:"short_code,omitempty"`
}

type DeviceRevocation struct {
	UserID            string    `json:"user_id"`
	DeviceID          string    `json:"device_id"`
	RevokedByDeviceID string    `json:"revoked_by_device_id,omitempty"`
	SignedNote        string    `json:"signed_note,omitempty"`
	RevokedAt         time.Time `json:"revoked_at"`
}

type RemoveDeviceResult struct {
	DeviceID        string   `json:"device_id"`
	SessionID       string   `json:"-"`
	SignedOut       bool     `json:"signed_out"`
	EndedSessions   []string `json:"-"`
	AffectedBotIDs  []string `json:"affected_bot_ids"`
	RefusedQueueCnt int64    `json:"refused_queue_count"`
}

func DeviceConfirmSignPayload(confirmationID, targetDeviceID, userPresentJKT, backgroundJKT string) []byte {
	raw, _ := security.CanonicalJSONValue(map[string]any{
		"background_jkt":   backgroundJKT,
		"confirmation_id":  confirmationID,
		"target_device_id": targetDeviceID,
		"user_present_jkt": userPresentJKT,
	})
	return raw
}

func DeviceRevokeSignPayload(targetDeviceID string) []byte {
	raw, _ := security.CanonicalJSONValue(map[string]any{
		"target_device_id": targetDeviceID,
	})
	return raw
}

func HashDeviceConfirmCode(code string) string {
	normalized := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	sum := sha256.Sum256([]byte("misty device confirm v1\x00" + normalized))
	return hex.EncodeToString(sum[:])
}

func GenerateDeviceConfirmCode() (string, string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	chars := make([]byte, 8)
	for i, b := range raw {
		chars[i] = deviceConfirmAlphabet[int(b)%len(deviceConfirmAlphabet)]
	}
	code := string(chars[:4]) + "-" + string(chars[4:])
	return code, HashDeviceConfirmCode(code), nil
}

func validateDeviceNamedKey(jkt string, jwk json.RawMessage, required bool) (string, json.RawMessage, error) {
	jkt = strings.TrimSpace(jkt)
	rawJWK := strings.TrimSpace(string(jwk))
	emptyJWK := rawJWK == "" || rawJWK == "{}" || rawJWK == "null"
	if jkt == "" && emptyJWK {
		if required {
			return "", nil, ErrSpaceInvalid
		}
		return "", json.RawMessage(`{}`), nil
	}
	if !security.ValidThumbprint(jkt) || emptyJWK {
		return "", nil, ErrSpaceInvalid
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(rawJWK), &fields); err != nil || fields == nil {
		return "", nil, ErrSpaceInvalid
	}
	kty, _ := fields["kty"].(string)
	crv, _ := fields["crv"].(string)
	xStr, _ := fields["x"].(string)
	yStr, _ := fields["y"].(string)
	if kty != "EC" || crv != "P-256" {
		return "", nil, ErrSpaceInvalid
	}
	xb, err := base64.RawURLEncoding.DecodeString(xStr)
	if err != nil || len(xb) != 32 {
		return "", nil, ErrSpaceInvalid
	}
	yb, err := base64.RawURLEncoding.DecodeString(yStr)
	if err != nil || len(yb) != 32 {
		return "", nil, ErrSpaceInvalid
	}
	point := make([]byte, 0, 65)
	point = append(point, 4)
	point = append(point, xb...)
	point = append(point, yb...)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return "", nil, ErrSpaceInvalid
	}
	if subtle.ConstantTimeCompare([]byte(security.Thumbprint(pub)), []byte(jkt)) != 1 {
		return "", nil, ErrSpaceInvalid
	}
	canonical, err := json.Marshal(security.PublicJWK(pub))
	if err != nil {
		return "", nil, ErrSpaceInvalid
	}
	return jkt, json.RawMessage(canonical), nil
}

const deviceConfirmationCols = `id,user_id,target_device_id,target_name,target_platform,
	user_present_jkt,user_present_jwk,background_jkt,background_jwk,
	state,confirmed_by_device_id,signed_note,attempts,expires_at,confirmed_at,created_at`

func scanDeviceConfirmation(scanner interface{ Scan(...any) error }) (*DeviceConfirmation, error) {
	var (
		c           DeviceConfirmation
		upJWK       []byte
		bgJWK       []byte
		confirmedAt sql.NullTime
	)
	if err := scanner.Scan(
		&c.ID, &c.UserID, &c.TargetDeviceID, &c.TargetName, &c.TargetPlatform,
		&c.UserPresentJKT, &upJWK, &c.BackgroundJKT, &bgJWK,
		&c.State, &c.ConfirmedByDeviceID, &c.SignedNote, &c.Attempts,
		&c.ExpiresAt, &confirmedAt, &c.CreatedAt,
	); err != nil {
		return nil, err
	}
	c.UserPresentJWK = json.RawMessage(upJWK)
	if len(bgJWK) > 0 && string(bgJWK) != "{}" {
		c.BackgroundJWK = json.RawMessage(bgJWK)
	}
	if confirmedAt.Valid {
		t := confirmedAt.Time.UTC()
		c.ConfirmedAt = &t
	}
	return &c, nil
}

func markDeviceSessionsConfirmedTx(ctx context.Context, tx *sql.Tx, userID, deviceID, sessionPublicID string) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE sessions
		SET device_confirmed_at = COALESCE(device_confirmed_at, now())
		WHERE user_id = $1 AND (
			($2 <> '' AND device_id = $2)
			OR ($3 <> '' AND (misty_session_public_id(token_hash) = $3
				OR parent_hash IN (SELECT token_hash FROM sessions WHERE user_id = $1 AND misty_session_public_id(token_hash) = $3)))
		)
	`, userID, deviceID, sessionPublicID)
	return err
}

func (db *Database) EvaluateLoginDeviceTrust(ctx context.Context, userID, sessionHash string, input DeviceKeyPairInput) (DeviceTrustLoginResult, error) {
	var result DeviceTrustLoginResult
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		var hasConfirmed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM account_devices WHERE user_id=$1 AND confirmed_at IS NOT NULL AND revoked_at IS NULL
		)`, userID).Scan(&hasConfirmed); err != nil {
			return err
		}

		deviceID := strings.ToLower(strings.TrimSpace(input.DeviceID))
		if deviceID != "" {
			if !ValidDeviceID(deviceID) {
				return ErrSpaceInvalid
			}
			var existingConfirmed, existingRevoked sql.NullTime
			err := tx.QueryRowContext(ctx, `SELECT confirmed_at, revoked_at FROM account_devices WHERE user_id=$1 AND device_id=$2`,
				userID, deviceID).Scan(&existingConfirmed, &existingRevoked)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if existingRevoked.Valid {
				return ErrDeviceRevoked
			}
			if existingConfirmed.Valid {
				if _, err := tx.ExecContext(ctx, `UPDATE sessions SET device_confirmed_at=now() WHERE user_id=$1 AND token_hash=$2`,
					userID, sessionHash); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE account_devices SET last_seen_at=now() WHERE user_id=$1 AND device_id=$2`,
					userID, deviceID); err != nil {
					return err
				}
				result.Confirmed = true
				return nil
			}
		}

		if !hasConfirmed {
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET device_confirmed_at=now() WHERE user_id=$1 AND token_hash=$2`,
				userID, sessionHash); err != nil {
				return err
			}
			if deviceID != "" && ValidAccountDevice(AccountDevice{ID: deviceID, Name: input.Name, Platform: input.Platform}) {
				upJKT, upJWK, err := validateDeviceNamedKey(input.UserPresentJKT, input.UserPresentJWK, false)
				if err != nil {
					return err
				}
				bgJKT, bgJWK, err := validateDeviceNamedKey(input.BackgroundJKT, input.BackgroundJWK, false)
				if err != nil {
					return err
				}
				if upJKT != "" && bgJKT != "" && upJKT == bgJKT {
					return ErrSpaceInvalid
				}
				sessionPub := security.SessionPublicIDFromHash(sessionHash)
				if _, err := tx.ExecContext(ctx, `INSERT INTO account_devices(
						user_id,device_id,name,platform,session_id,confirmed_at,user_present_jkt,user_present_jwk,background_jkt,background_jwk
					) VALUES($1,$2,$3,$4,$5,now(),$6,$7,$8,$9)
					ON CONFLICT(user_id,device_id) DO UPDATE SET
						name=EXCLUDED.name,platform=EXCLUDED.platform,session_id=EXCLUDED.session_id,
						confirmed_at=COALESCE(account_devices.confirmed_at,now()),
						user_present_jkt=CASE WHEN EXCLUDED.user_present_jkt<>'' THEN EXCLUDED.user_present_jkt ELSE account_devices.user_present_jkt END,
						user_present_jwk=CASE WHEN EXCLUDED.user_present_jkt<>'' THEN EXCLUDED.user_present_jwk ELSE account_devices.user_present_jwk END,
						background_jkt=CASE WHEN EXCLUDED.background_jkt<>'' THEN EXCLUDED.background_jkt ELSE account_devices.background_jkt END,
						background_jwk=CASE WHEN EXCLUDED.background_jkt<>'' THEN EXCLUDED.background_jwk ELSE account_devices.background_jwk END,
						last_seen_at=now()`,
					userID, deviceID, strings.TrimSpace(input.Name), input.Platform, sessionPub,
					upJKT, string(upJWK), bgJKT, string(bgJWK)); err != nil {
					return err
				}
			}
			result.Confirmed = true
			return nil
		}

		if deviceID != "" && ValidAccountDevice(AccountDevice{ID: deviceID, Name: input.Name, Platform: input.Platform}) &&
			strings.TrimSpace(input.UserPresentJKT) != "" && len(input.UserPresentJWK) > 0 {
			conf, shortCode, err := createDeviceConfirmationTx(ctx, tx, userID, DeviceKeyPairInput{
				DeviceID:       deviceID,
				Name:           strings.TrimSpace(input.Name),
				Platform:       input.Platform,
				UserPresentJKT: input.UserPresentJKT,
				UserPresentJWK: input.UserPresentJWK,
				BackgroundJKT:  input.BackgroundJKT,
				BackgroundJWK:  input.BackgroundJWK,
			})
			if err != nil {
				return err
			}
			result.Confirmation = conf
			result.ShortCode = shortCode
		}
		result.Confirmed = false
		return nil
	})
	return result, err
}

func createDeviceConfirmationTx(ctx context.Context, tx *sql.Tx, userID string, input DeviceKeyPairInput) (*DeviceConfirmation, string, error) {
	if !ValidAccountDevice(AccountDevice{ID: input.DeviceID, Name: input.Name, Platform: input.Platform}) {
		return nil, "", ErrSpaceInvalid
	}
	upJKT, upJWK, err := validateDeviceNamedKey(input.UserPresentJKT, input.UserPresentJWK, true)
	if err != nil {
		return nil, "", err
	}
	bgJKT, bgJWK, err := validateDeviceNamedKey(input.BackgroundJKT, input.BackgroundJWK, false)
	if err != nil {
		return nil, "", err
	}
	if bgJKT != "" && bgJKT == upJKT {
		return nil, "", ErrSpaceInvalid
	}
	var revoked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_devices WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NOT NULL)`,
		userID, input.DeviceID).Scan(&revoked); err != nil {
		return nil, "", err
	}
	if revoked {
		return nil, "", ErrDeviceRevoked
	}
	if _, err := tx.ExecContext(ctx, `UPDATE account_device_confirmations SET state='expired'
		WHERE user_id=$1 AND target_device_id=$2 AND state='pending'`, userID, input.DeviceID); err != nil {
		return nil, "", err
	}
	code, codeHash, err := GenerateDeviceConfirmCode()
	if err != nil {
		return nil, "", err
	}
	confID := "dc_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	expiresAt := time.Now().UTC().Add(DeviceConfirmationTTL)
	conf, err := scanDeviceConfirmation(tx.QueryRowContext(ctx, `INSERT INTO account_device_confirmations(
			id,user_id,target_device_id,target_name,target_platform,
			user_present_jkt,user_present_jwk,background_jkt,background_jwk,
			short_code_hash,state,expires_at
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'pending',$11)
		RETURNING `+deviceConfirmationCols,
		confID, userID, input.DeviceID, strings.TrimSpace(input.Name), input.Platform,
		upJKT, string(upJWK), bgJKT, string(bgJWK), codeHash, expiresAt))
	if err != nil {
		return nil, "", err
	}
	if err := notifyAccountEventTx(ctx, tx, AccountEvent{
		UserID:   userID,
		Topic:    AccountTopicDeviceConfirmationRequested,
		ID:       conf.ID,
		Name:     conf.TargetName,
		Platform: conf.TargetPlatform,
	}); err != nil {
		return nil, "", err
	}
	return conf, code, nil
}

func (db *Database) CreateDeviceConfirmation(ctx context.Context, userID, sessionHash string, input DeviceKeyPairInput) (*DeviceConfirmation, string, error) {
	input.DeviceID = strings.ToLower(strings.TrimSpace(input.DeviceID))
	input.Name = strings.TrimSpace(input.Name)
	input.Platform = strings.ToLower(strings.TrimSpace(input.Platform))
	var (
		conf *DeviceConfirmation
		code string
	)
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		if sessionHash != "" {
			sessionPub := security.SessionPublicIDFromHash(sessionHash)
			if err := checkSessionDeviceTx(ctx, tx, userID, sessionPub, input.DeviceID); err != nil {
				return err
			}
			if err := bindSessionDeviceTx(ctx, tx, userID, sessionPub, input.DeviceID); err != nil {
				return err
			}
		}
		var err error
		conf, code, err = createDeviceConfirmationTx(ctx, tx, userID, input)
		return err
	})
	return conf, code, err
}
