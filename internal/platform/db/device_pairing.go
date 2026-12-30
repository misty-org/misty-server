package db

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	DevicePairingOfferTTL      = 2 * time.Minute
	DevicePairingClaimTTL      = 3 * time.Minute
	DevicePairingMaxWrongCodes = 5
	DevicePairingCodeLength    = 8
	DevicePairingPrefixLength  = 4
	DevicePairingURLPrefix     = "misty://pair?code="

	DevicePairingWaiting    = "waiting"
	DevicePairingClaimed    = "claimed"
	DevicePairingApproved   = "approved"
	DevicePairingRefused    = "refused"
	DevicePairingExpired    = "expired"
	DevicePairingSuperseded = "superseded"
)

var (
	devicePairingOfferIDPattern = regexp.MustCompile(`^dp_[A-Za-z0-9_-]{16,128}$`)

	ErrPairingOfferNotFound  = errors.New("pairing offer not found")
	ErrPairingOfferExpired   = errors.New("pairing offer expired")
	ErrPairingOfferExhausted = errors.New("could not choose a pairing code")
	ErrPairingClaimPending   = errors.New("a phone is already waiting for approval")
	ErrPairingAlreadyDecided = errors.New("pairing offer was already decided")
)

type PairingAlreadyDecidedError struct {
	Decision string
}

func (e *PairingAlreadyDecidedError) Error() string {
	return "pairing offer was already " + e.Decision
}

func (e *PairingAlreadyDecidedError) Unwrap() error {
	return ErrPairingAlreadyDecided
}

type DevicePairingOffer struct {
	ID         string    `json:"id"`
	Code       string    `json:"code"`
	PairingURL string    `json:"pairing_url"`
	ExpiresIn  int       `json:"expires_in"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type DevicePairingClaim struct {
	ConfirmationID string    `json:"confirmation_id"`
	TargetDeviceID string    `json:"target_device_id"`
	TargetName     string    `json:"target_name"`
	TargetPlatform string    `json:"target_platform"`
	UserPresentJKT string    `json:"user_present_jkt"`
	BackgroundJKT  string    `json:"background_jkt"`
	ClaimedAt      time.Time `json:"claimed_at"`
	ClaimExpiresAt time.Time `json:"claim_expires_at"`
}

type DevicePairingStatus struct {
	ID        string              `json:"id"`
	State     string              `json:"state"`
	ExpiresAt time.Time           `json:"expires_at"`
	Claim     *DevicePairingClaim `json:"claim,omitempty"`
}

type ClaimDevicePairingInput struct {
	PairingCode    string
	Name           string
	DeviceID       string
	Platform       string
	DPoPJKT        string
	UserPresentJKT string
	UserPresentJWK json.RawMessage
	BackgroundJKT  string
	BackgroundJWK  json.RawMessage
}

func expireStalePairingOffersForUserTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE device_pairing_offers
		SET state='expired', decided_at=now()
		WHERE user_id=$1 AND state='waiting' AND expires_at<=now()`, userID); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `UPDATE device_pairing_offers
		SET state='expired', decided_at=now()
		WHERE user_id=$1 AND state='claimed' AND claim_expires_at<=now()
		RETURNING device_sign_in_id_hash`, userID)
	if err != nil {
		return err
	}
	var expiredSignIns []string
	for rows.Next() {
		var signInHash string
		if err := rows.Scan(&signInHash); err != nil {
			rows.Close()
			return err
		}
		if signInHash != "" {
			expiredSignIns = append(expiredSignIns, signInHash)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, signInHash := range expiredSignIns {
		if _, err := tx.ExecContext(ctx, `UPDATE device_sign_in_requests
			SET state='expired', decided_at=now()
			WHERE id_hash=$1 AND state='pending'`, signInHash); err != nil {
			return err
		}
		if err := notifyDeviceSignInTx(ctx, tx, signInHash); err != nil {
			return err
		}
	}
	return nil
}

func (db *Database) CreateDevicePairingOffer(ctx context.Context, userID, issuerDeviceID string) (DevicePairingOffer, error) {
	issuerDeviceID = strings.ToLower(strings.TrimSpace(issuerDeviceID))
	if issuerDeviceID != "" && !ValidDeviceID(issuerDeviceID) {
		issuerDeviceID = ""
	}
	token, err := security.GenerateSecureToken()
	if err != nil {
		return DevicePairingOffer{}, err
	}
	offerID := "dp_" + token

	for attempt := 0; attempt < 8; attempt++ {
		code, err := newPairingCode()
		if err != nil {
			return DevicePairingOffer{}, err
		}
		prefix := code[:DevicePairingPrefixLength]
		hash := HashPairingCode(code)
		var (
			expiresAt time.Time
			inserted  bool
		)
		err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "pair:"+userID); err != nil {
				return err
			}
			if err := requireActiveAccountTx(ctx, tx, userID); err != nil {
				return err
			}
			if err := expireStalePairingOffersForUserTx(ctx, tx, userID); err != nil {
				return err
			}
			var claimPending bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM device_pairing_offers
				WHERE user_id=$1 AND state='claimed' AND claim_expires_at>now()
			)`, userID).Scan(&claimPending); err != nil {
				return err
			}
			if claimPending {
				return ErrPairingClaimPending
			}
			if _, err := tx.ExecContext(ctx, `UPDATE device_pairing_offers
				SET state='expired', decided_at=now()
				WHERE state='waiting' AND code_prefix=$1 AND expires_at<=now()`, prefix); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE device_pairing_offers
				SET state='superseded', decided_at=now()
				WHERE user_id=$1 AND state='waiting'`, userID); err != nil {
				return err
			}
			err := tx.QueryRowContext(ctx, `INSERT INTO device_pairing_offers(
					id, user_id, issuer_device_id, code_prefix, code_hash, expires_at
				) VALUES($1,$2,$3,$4,$5,now()+make_interval(secs => $6))
				ON CONFLICT (code_prefix) WHERE state='waiting' DO NOTHING
				RETURNING expires_at`,
				offerID, userID, issuerDeviceID, prefix, hash, DevicePairingOfferTTL.Seconds()).Scan(&expiresAt)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			inserted = err == nil
			return err
		})
		if err != nil {
			return DevicePairingOffer{}, err
		}
		if inserted {
			formatted := FormatPairingCode(code)
			return DevicePairingOffer{
				ID:         offerID,
				Code:       formatted,
				PairingURL: DevicePairingURLPrefix + formatted,
				ExpiresIn:  int(DevicePairingOfferTTL.Seconds()),
				ExpiresAt:  expiresAt.UTC(),
			}, nil
		}
	}
	return DevicePairingOffer{}, ErrPairingOfferExhausted
}

func (db *Database) ClaimDevicePairingOffer(ctx context.Context, deviceSignInIDHash string, input ClaimDevicePairingInput) (string, time.Time, error) {
	code, ok := NormalizePairingCode(input.PairingCode)
	if !ok {
		return "", time.Time{}, ErrPairingOfferNotFound
	}
	deviceID := strings.ToLower(strings.TrimSpace(input.DeviceID))
	platform := strings.ToLower(strings.TrimSpace(input.Platform))
	name := strings.TrimSpace(input.Name)
	if !ValidDeviceID(deviceID) || (platform != "ios" && platform != "android") || name == "" {
		return "", time.Time{}, ErrSpaceInvalid
	}
	upJKT, upJWK, err := validateDeviceNamedKey(input.UserPresentJKT, input.UserPresentJWK, true)
	if err != nil {
		return "", time.Time{}, err
	}
	bgJKT, bgJWK, err := validateDeviceNamedKey(input.BackgroundJKT, input.BackgroundJWK, true)
	if err != nil {
		return "", time.Time{}, err
	}
	if upJKT == bgJKT || subtle.ConstantTimeCompare([]byte(bgJKT), []byte(strings.TrimSpace(input.DPoPJKT))) != 1 {
		return "", time.Time{}, ErrSpaceInvalid
	}

	prefix := code[:DevicePairingPrefixLength]
	wantHash := HashPairingCode(code)

	var (
		signInCode     string
		claimExpiresAt time.Time
		wrongCode      bool
	)
	err = db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var (
			offerID        string
			userID         string
			storedCodeHash string
			failedAttempts int
		)
		err := tx.QueryRowContext(ctx, `SELECT id, user_id, code_hash, failed_attempts
			FROM device_pairing_offers
			WHERE code_prefix=$1 AND state='waiting' AND expires_at>now()
			FOR UPDATE`, prefix).Scan(&offerID, &userID, &storedCodeHash, &failedAttempts)
		if errors.Is(err, sql.ErrNoRows) {
			wrongCode = true
			return nil
		}
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare([]byte(storedCodeHash), []byte(wantHash)) != 1 {
			wrongCode = true
			nextFailed := failedAttempts + 1
			if nextFailed >= DevicePairingMaxWrongCodes {
				_, err = tx.ExecContext(ctx, `UPDATE device_pairing_offers
					SET failed_attempts=$2, state='expired', decided_at=now()
					WHERE id=$1`, offerID, DevicePairingMaxWrongCodes)
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE device_pairing_offers
				SET failed_attempts=$2 WHERE id=$1`, offerID, nextFailed)
			return err
		}

		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		if err := requireActiveAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		var revoked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM account_devices
			WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NOT NULL
		)`, userID, deviceID).Scan(&revoked); err != nil {
			return err
		}
		if revoked {
			return ErrDeviceRevoked
		}
		held, err := deviceHeldByAnotherKeyTx(ctx, tx, userID, deviceID, bgJKT)
		if err != nil {
			return err
		}
		if held {
			return ErrDeviceMismatch
		}

		insertedSignIn := false
		for attempt := 0; attempt < 8; attempt++ {
			candidate, err := accounts.NewUserCode()
			if err != nil {
				return err
			}
			signInPrefix := accounts.UserCodePrefix(candidate)
			if _, err := tx.ExecContext(ctx, `UPDATE device_sign_in_requests
				SET state='expired', decided_at=now()
				WHERE state='pending' AND code_prefix=$1 AND expires_at<=now()`, signInPrefix); err != nil {
				return err
			}
			err = tx.QueryRowContext(ctx, `INSERT INTO device_sign_in_requests(
					id_hash, name, client, code_prefix, code_hash, expires_at, dpop_jkt, target_device_id, target_platform
				) VALUES($1,$2,$3,$4,$5,now()+make_interval(secs => $6),$7,$8,$9)
				ON CONFLICT (code_prefix) WHERE state='pending' DO NOTHING
				RETURNING expires_at`,
				deviceSignInIDHash, name, SessionClientPhone, signInPrefix, accounts.HashUserCode(candidate),
				DevicePairingClaimTTL.Seconds(), bgJKT, deviceID, platform).Scan(&claimExpiresAt)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			signInCode = candidate
			insertedSignIn = true
			break
		}
		if !insertedSignIn {
			return ErrDeviceSignInExhausted
		}

		confirmationID := "dc_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		if _, err := tx.ExecContext(ctx, `UPDATE device_pairing_offers
			SET state='claimed',
				device_sign_in_id_hash=$2,
				confirmation_id=$3,
				target_device_id=$4,
				target_name=$5,
				target_platform=$6,
				user_present_jkt=$7,
				user_present_jwk=$8,
				background_jkt=$9,
				background_jwk=$10,
				claimed_at=now(),
				claim_expires_at=$11
			WHERE id=$1 AND state='waiting'`,
			offerID, deviceSignInIDHash, confirmationID, deviceID, name, platform,
			upJKT, string(upJWK), bgJKT, string(bgJWK), claimExpiresAt); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return "", time.Time{}, err
	}
	if wrongCode {
		return "", time.Time{}, ErrPairingOfferNotFound
	}
	return signInCode, claimExpiresAt.UTC(), nil
}

func (db *Database) GetDevicePairingOffer(ctx context.Context, userID, offerID string) (DevicePairingStatus, error) {
	if !ValidDevicePairingOfferID(offerID) {
		return DevicePairingStatus{}, ErrPairingOfferNotFound
	}
	var out DevicePairingStatus
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if err := expireStalePairingOffersForUserTx(ctx, tx, userID); err != nil {
			return err
		}
		var (
			confirmationID string
			targetDeviceID string
			targetName     string
			targetPlatform string
			upJKT          string
			bgJKT          string
			claimedAt      sql.NullTime
			claimExpiresAt sql.NullTime
		)
		err := tx.QueryRowContext(ctx, `SELECT id, state, expires_at,
				confirmation_id, target_device_id, target_name, target_platform,
				user_present_jkt, background_jkt, claimed_at, claim_expires_at
			FROM device_pairing_offers
			WHERE id=$1 AND user_id=$2`, offerID, userID).Scan(
			&out.ID, &out.State, &out.ExpiresAt,
			&confirmationID, &targetDeviceID, &targetName, &targetPlatform,
			&upJKT, &bgJKT, &claimedAt, &claimExpiresAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPairingOfferNotFound
		}
		if err != nil {
			return err
		}
		out.ExpiresAt = out.ExpiresAt.UTC()
		if out.State == DevicePairingClaimed && claimedAt.Valid && claimExpiresAt.Valid {
			out.Claim = &DevicePairingClaim{
				ConfirmationID: confirmationID,
				TargetDeviceID: targetDeviceID,
				TargetName:     targetName,
				TargetPlatform: targetPlatform,
				UserPresentJKT: upJKT,
				BackgroundJKT:  bgJKT,
				ClaimedAt:      claimedAt.Time.UTC(),
				ClaimExpiresAt: claimExpiresAt.Time.UTC(),
			}
		}
		return nil
	})
	return out, err
}
