package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
)

func (db *Database) ApproveDevicePairingOffer(ctx context.Context, userID, confirmerDeviceID, offerID, signedNote string) (bool, error) {
	if !ValidDevicePairingOfferID(offerID) {
		return false, ErrPairingOfferNotFound
	}
	confirmerDeviceID = strings.ToLower(strings.TrimSpace(confirmerDeviceID))
	signedNote = strings.TrimSpace(signedNote)
	var deviceConfirmed bool

	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		var (
			state          string
			codeHash       string
			signInIDHash   string
			confirmationID string
			targetDeviceID string
			targetName     string
			targetPlatform string
			upJKT          string
			upJWK          []byte
			bgJKT          string
			bgJWK          []byte
			claimExpiresAt sql.NullTime
		)
		err := tx.QueryRowContext(ctx, `SELECT state, code_hash, device_sign_in_id_hash,
				confirmation_id, target_device_id, target_name, target_platform,
				user_present_jkt, user_present_jwk, background_jkt, background_jwk,
				claim_expires_at
			FROM device_pairing_offers
			WHERE id=$1 AND user_id=$2 FOR UPDATE`, offerID, userID).Scan(
			&state, &codeHash, &signInIDHash,
			&confirmationID, &targetDeviceID, &targetName, &targetPlatform,
			&upJKT, &upJWK, &bgJKT, &bgJWK, &claimExpiresAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPairingOfferNotFound
		}
		if err != nil {
			return err
		}
		if state == DevicePairingApproved {
			var confirmed bool
			_ = tx.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM account_device_confirmations
				WHERE id=$1 AND user_id=$2 AND state='confirmed'
			)`, confirmationID, userID).Scan(&confirmed)
			deviceConfirmed = confirmed
			return nil
		}
		if state == DevicePairingRefused {
			return &PairingAlreadyDecidedError{Decision: DevicePairingRefused}
		}
		if state != DevicePairingClaimed || !claimExpiresAt.Valid || !time.Now().UTC().Before(claimExpiresAt.Time) {
			if _, err := tx.ExecContext(ctx, `UPDATE device_pairing_offers
				SET state='expired', decided_at=now() WHERE id=$1`, offerID); err != nil {
				return err
			}
			if signInIDHash != "" {
				if _, err := tx.ExecContext(ctx, `UPDATE device_sign_in_requests
					SET state='expired', decided_at=now()
					WHERE id_hash=$1 AND state='pending'`, signInIDHash); err != nil {
					return err
				}
				_ = notifyDeviceSignInTx(ctx, tx, signInIDHash)
			}
			return ErrPairingOfferExpired
		}

		// Check target device revocation & limits before approving anything.
		var targetRevoked sql.NullTime
		var targetKnown bool
		err = tx.QueryRowContext(ctx, `SELECT true, revoked_at FROM account_devices
			WHERE user_id=$1 AND device_id=$2`, userID, targetDeviceID).Scan(&targetKnown, &targetRevoked)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if targetKnown && targetRevoked.Valid {
			return ErrDeviceRevoked
		}

		// Cryptographic confirmation (`misty.device.confirm.v1`) pins both phone keys into
		// `account_device_confirmations` and `account_devices`. Without a verified signature,
		// the phone receives only an unconfirmed session and must still complete device confirmation.
		if signedNote != "" {
			if !ValidDeviceID(confirmerDeviceID) {
				return ErrSpaceForbidden
			}
			var confirmerJKT string
			var confirmerConfirmed sql.NullTime
			err := tx.QueryRowContext(ctx, `SELECT user_present_jkt, confirmed_at FROM account_devices
				WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NULL`,
				userID, confirmerDeviceID).Scan(&confirmerJKT, &confirmerConfirmed)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && (!confirmerConfirmed.Valid || !security.ValidThumbprint(confirmerJKT))) {
				return ErrSpaceForbidden
			}
			if err != nil {
				return err
			}
			payload := DeviceConfirmSignPayload(confirmationID, targetDeviceID, upJKT, bgJKT)
			if _, err := security.VerifySignedRecord(signedNote, security.DomainDeviceConfirm, payload, confirmerJKT); err != nil {
				return ErrInvalidSignedRecord
			}
			if !targetKnown {
				limits, _, err := accountControlsTx(ctx, tx, userID)
				if err != nil {
					return err
				}
				if limits.Devices != nil {
					var count int64
					if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM account_devices
						WHERE user_id=$1 AND revoked_at IS NULL`, userID).Scan(&count); err != nil {
						return err
					}
					if count >= *limits.Devices {
						return ErrDeviceLimit
					}
				}
			}

			if _, err := tx.ExecContext(ctx, `UPDATE account_device_confirmations SET state='expired'
				WHERE user_id=$1 AND target_device_id=$2 AND state='pending'`, userID, targetDeviceID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_device_confirmations(
					id, user_id, target_device_id, target_name, target_platform,
					user_present_jkt, user_present_jwk, background_jkt, background_jwk,
					short_code_hash, state, confirmed_by_device_id, signed_note, expires_at, confirmed_at
				) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'confirmed',$11,$12,$13,now())`,
				confirmationID, userID, targetDeviceID, targetName, targetPlatform,
				upJKT, string(upJWK), bgJKT, string(bgJWK),
				codeHash, confirmerDeviceID, signedNote, claimExpiresAt.Time); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_devices(
					user_id, device_id, name, platform, confirmed_at, confirmed_by_device_id,
					user_present_jkt, user_present_jwk, background_jkt, background_jwk, last_seen_at
				) VALUES($1,$2,$3,$4,now(),$5,$6,$7,$8,$9,now())
				ON CONFLICT(user_id, device_id) DO UPDATE SET
					name=EXCLUDED.name,
					platform=EXCLUDED.platform,
					confirmed_at=now(),
					confirmed_by_device_id=EXCLUDED.confirmed_by_device_id,
					user_present_jkt=EXCLUDED.user_present_jkt,
					user_present_jwk=EXCLUDED.user_present_jwk,
					background_jkt=EXCLUDED.background_jkt,
					background_jwk=EXCLUDED.background_jwk,
					last_seen_at=now()`,
				userID, targetDeviceID, targetName, targetPlatform, confirmerDeviceID,
				upJKT, string(upJWK), bgJKT, string(bgJWK)); err != nil {
				return err
			}
			if err := markDeviceSessionsConfirmedTx(ctx, tx, userID, targetDeviceID, ""); err != nil {
				return err
			}
			if err := notifyAccountEventTx(ctx, tx, AccountEvent{
				UserID: userID, Topic: AccountTopicDeviceConfirmed, ID: targetDeviceID,
			}); err != nil {
				return err
			}
			deviceConfirmed = true
		}

		if _, err := tx.ExecContext(ctx, `UPDATE device_pairing_offers
			SET state='approved', decided_at=now() WHERE id=$1`, offerID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE device_sign_in_requests
			SET state='approved', approved_user_id=$2, decided_at=now(),
				confirmed_at=CASE WHEN $3 THEN now() ELSE NULL END
			WHERE id_hash=$1 AND state='pending'`, signInIDHash, userID, deviceConfirmed); err != nil {
			return err
		}
		return notifyDeviceSignInTx(ctx, tx, signInIDHash)
	})
	return deviceConfirmed, err
}

func (db *Database) RefuseDevicePairingOffer(ctx context.Context, userID, offerID string) error {
	if !ValidDevicePairingOfferID(offerID) {
		return ErrPairingOfferNotFound
	}
	return db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		var (
			state        string
			signInIDHash string
		)
		err := tx.QueryRowContext(ctx, `SELECT state, device_sign_in_id_hash
			FROM device_pairing_offers
			WHERE id=$1 AND user_id=$2 FOR UPDATE`, offerID, userID).Scan(&state, &signInIDHash)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPairingOfferNotFound
		}
		if err != nil {
			return err
		}
		if state == DevicePairingRefused || state == DevicePairingExpired || state == DevicePairingSuperseded {
			return nil
		}
		if state == DevicePairingApproved {
			return &PairingAlreadyDecidedError{Decision: DevicePairingApproved}
		}
		nextState := DevicePairingRefused
		if state == DevicePairingWaiting {
			nextState = DevicePairingExpired
		}
		if _, err := tx.ExecContext(ctx, `UPDATE device_pairing_offers
			SET state=$2, decided_at=now() WHERE id=$1`, offerID, nextState); err != nil {
			return err
		}
		if signInIDHash != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE device_sign_in_requests
				SET state='refused', decided_at=now()
				WHERE id_hash=$1 AND state='pending'`, signInIDHash); err != nil {
				return err
			}
			return notifyDeviceSignInTx(ctx, tx, signInIDHash)
		}
		return nil
	})
}

func purgeExpiredDevicePairingOffersTx(ctx context.Context, tx *sql.Tx, limit int) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM device_pairing_offers WHERE ctid IN (
		SELECT ctid FROM device_pairing_offers
		WHERE GREATEST(expires_at, COALESCE(claim_expires_at, expires_at)) <= now() - interval '5 minutes'
		LIMIT $1
	)`, limit)
	return err
}
