package db

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/misty-org/misty-server/internal/platform/security"
)

func (db *Database) SessionDeviceConfirmed(ctx context.Context, userID, sessionHash string) (bool, error) {
	if userID == "" || sessionHash == "" {
		return false, nil
	}
	key := userID + "\x00" + sessionHash
	if db.confirmedSessions.has(key) {
		return true, nil
	}
	var confirmed, forGood bool
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var (
			sessionConfirmedAt sql.NullTime
			parentConfirmedAt  sql.NullTime
			sessionCreatedAt   time.Time
			deviceID           string
		)
		err := tx.QueryRowContext(ctx, `
			SELECT s.device_confirmed_at, p.device_confirmed_at, s.created_at, COALESCE(s.device_id,'')
			FROM sessions s
			LEFT JOIN sessions p ON p.token_hash = s.parent_hash
			WHERE s.token_hash = $1 AND s.user_id = $2 AND s.expires_at > now()
		`, sessionHash, userID).Scan(&sessionConfirmedAt, &parentConfirmedAt, &sessionCreatedAt, &deviceID)
		if errors.Is(err, sql.ErrNoRows) {
			confirmed = false
			return nil
		}
		if err != nil {
			return err
		}
		if sessionConfirmedAt.Valid || parentConfirmedAt.Valid {
			confirmed, forGood = true, true
			return nil
		}
		if deviceID != "" {
			var pending bool
			if err := tx.QueryRowContext(ctx, `
				SELECT EXISTS(
					SELECT 1 FROM account_device_confirmations
					WHERE user_id=$1 AND target_device_id=$2 AND state='pending' AND expires_at>now()
				)`, userID, deviceID).Scan(&pending); err != nil {
				return err
			}
			if pending {
				confirmed = false
				return nil
			}
		}
		var firstConfirmedAt sql.NullTime
		if err := tx.QueryRowContext(ctx, `
			SELECT min(confirmed_at) FROM account_devices
			WHERE user_id=$1 AND confirmed_at IS NOT NULL AND revoked_at IS NULL
		`, userID).Scan(&firstConfirmedAt); err != nil {
			return err
		}
		if !firstConfirmedAt.Valid {
			confirmed = true
			return nil
		}
		confirmed = sessionCreatedAt.Before(firstConfirmedAt.Time)
		return nil
	})
	if err == nil && forGood {
		db.confirmedSessions.add(key)
	}
	return confirmed, err
}

func (db *Database) CurrentDeviceConfirmation(ctx context.Context, userID, sessionHash string) (*DeviceConfirmation, bool, error) {
	var (
		conf      *DeviceConfirmation
		confirmed bool
	)
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var deviceID string
		var confirmedAt sql.NullTime
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(device_id,''), device_confirmed_at FROM sessions
			WHERE token_hash=$1 AND user_id=$2 AND expires_at>now()`, sessionHash, userID).Scan(&deviceID, &confirmedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSessionNotFound
		}
		if err != nil {
			return err
		}
		confirmed = confirmedAt.Valid
		if _, err := tx.ExecContext(ctx, `UPDATE account_device_confirmations SET state='expired'
			WHERE user_id=$1 AND state='pending' AND expires_at<=now()`, userID); err != nil {
			return err
		}
		if deviceID == "" {
			return nil
		}
		row := tx.QueryRowContext(ctx, `SELECT `+deviceConfirmationCols+`
			FROM account_device_confirmations
			WHERE user_id=$1 AND target_device_id=$2
			ORDER BY created_at DESC LIMIT 1`, userID, deviceID)
		item, err := scanDeviceConfirmation(row)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		conf = item
		return nil
	})
	return conf, confirmed, err
}

func (db *Database) ConfirmDevice(ctx context.Context, userID, confirmerDeviceID, confirmationID, shortCode, signedNote string) (*DeviceConfirmation, *AccountDevice, error) {
	confirmerDeviceID = strings.ToLower(strings.TrimSpace(confirmerDeviceID))
	confirmationID = strings.TrimSpace(confirmationID)
	if !ValidDeviceID(confirmerDeviceID) || confirmationID == "" || strings.TrimSpace(shortCode) == "" || strings.TrimSpace(signedNote) == "" {
		return nil, nil, ErrSpaceInvalid
	}
	var (
		conf     *DeviceConfirmation
		device   *AccountDevice
		checkErr error
	)
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		var confirmerJKT string
		var confirmerConfirmed sql.NullTime
		err := tx.QueryRowContext(ctx, `SELECT user_present_jkt, confirmed_at FROM account_devices
			WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NULL`, userID, confirmerDeviceID).
			Scan(&confirmerJKT, &confirmerConfirmed)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (!confirmerConfirmed.Valid || !security.ValidThumbprint(confirmerJKT))) {
			return ErrSpaceForbidden
		}
		if err != nil {
			return err
		}

		var shortCodeHash string
		var cur DeviceConfirmation
		var upJWK, bgJWK []byte
		var confirmedAt sql.NullTime
		err = tx.QueryRowContext(ctx, `SELECT `+deviceConfirmationCols+`, short_code_hash
			FROM account_device_confirmations
			WHERE id=$1 AND user_id=$2 FOR UPDATE`, confirmationID, userID).
			Scan(&cur.ID, &cur.UserID, &cur.TargetDeviceID, &cur.TargetName, &cur.TargetPlatform,
				&cur.UserPresentJKT, &upJWK, &cur.BackgroundJKT, &bgJWK,
				&cur.State, &cur.ConfirmedByDeviceID, &cur.SignedNote, &cur.Attempts,
				&cur.ExpiresAt, &confirmedAt, &cur.CreatedAt, &shortCodeHash)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConfirmationNotFound
		}
		if err != nil {
			return err
		}
		if cur.State != "pending" {
			return ErrConfirmationExpired
		}
		if time.Now().UTC().After(cur.ExpiresAt) {
			checkErr = ErrConfirmationExpired
			_, err = tx.ExecContext(ctx, `UPDATE account_device_confirmations SET state='expired' WHERE id=$1`, confirmationID)
			return err
		}
		if cur.Attempts >= DeviceConfirmationMaxAttempts {
			checkErr = ErrConfirmationLocked
			_, err = tx.ExecContext(ctx, `UPDATE account_device_confirmations SET state='expired' WHERE id=$1`, confirmationID)
			return err
		}

		gotHash := HashDeviceConfirmCode(shortCode)
		if subtle.ConstantTimeCompare([]byte(shortCodeHash), []byte(gotHash)) != 1 {
			nextState := "pending"
			if cur.Attempts+1 >= DeviceConfirmationMaxAttempts {
				nextState = "expired"
				checkErr = ErrConfirmationLocked
			} else {
				checkErr = ErrConfirmationInvalidCode
			}
			_, err = tx.ExecContext(ctx, `UPDATE account_device_confirmations SET attempts=attempts+1, state=$2 WHERE id=$1`,
				confirmationID, nextState)
			return err
		}

		payload := DeviceConfirmSignPayload(cur.ID, cur.TargetDeviceID, cur.UserPresentJKT, cur.BackgroundJKT)
		if _, err := security.VerifySignedRecord(signedNote, security.DomainDeviceConfirm, payload, confirmerJKT); err != nil {
			return ErrInvalidSignedRecord
		}

		var targetRevoked sql.NullTime
		var targetKnown bool
		err = tx.QueryRowContext(ctx, `SELECT true, revoked_at FROM account_devices WHERE user_id=$1 AND device_id=$2`,
			userID, cur.TargetDeviceID).Scan(&targetKnown, &targetRevoked)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if targetKnown && targetRevoked.Valid {
			return ErrDeviceRevoked
		}
		if !targetKnown {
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

		storedDev, err := scanAccountDevice(tx.QueryRowContext(ctx, `INSERT INTO account_devices(
				user_id,device_id,name,platform,confirmed_at,confirmed_by_device_id,
				user_present_jkt,user_present_jwk,background_jkt,background_jwk,last_seen_at
			) VALUES($1,$2,$3,$4,now(),$5,$6,$7,$8,$9,now())
			ON CONFLICT(user_id,device_id) DO UPDATE SET
				name=EXCLUDED.name,
				platform=EXCLUDED.platform,
				confirmed_at=now(),
				confirmed_by_device_id=EXCLUDED.confirmed_by_device_id,
				user_present_jkt=EXCLUDED.user_present_jkt,
				user_present_jwk=EXCLUDED.user_present_jwk,
				background_jkt=EXCLUDED.background_jkt,
				background_jwk=EXCLUDED.background_jwk,
				last_seen_at=now()
			RETURNING `+accountDeviceColumns,
			userID, cur.TargetDeviceID, cur.TargetName, cur.TargetPlatform, confirmerDeviceID,
			cur.UserPresentJKT, string(upJWK), cur.BackgroundJKT, string(bgJWK)))
		if err != nil {
			return err
		}
		if err := markDeviceSessionsConfirmedTx(ctx, tx, userID, cur.TargetDeviceID, ""); err != nil {
			return err
		}
		updatedConf, err := scanDeviceConfirmation(tx.QueryRowContext(ctx, `UPDATE account_device_confirmations
			SET state='confirmed', confirmed_by_device_id=$2, signed_note=$3, confirmed_at=now()
			WHERE id=$1 RETURNING `+deviceConfirmationCols, confirmationID, confirmerDeviceID, signedNote))
		if err != nil {
			return err
		}
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID: userID, Topic: AccountTopicDeviceConfirmed, ID: cur.TargetDeviceID,
		}); err != nil {
			return err
		}
		conf = updatedConf
		device = &storedDev
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if checkErr != nil {
		return nil, nil, checkErr
	}
	return conf, device, nil
}

func (db *Database) RefuseDeviceConfirmation(ctx context.Context, userID, actorDeviceID, confirmationID string) (*DeviceConfirmation, []string, error) {
	confirmationID = strings.TrimSpace(confirmationID)
	if confirmationID == "" {
		return nil, nil, ErrSpaceInvalid
	}
	var (
		conf  *DeviceConfirmation
		ended []string
	)
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if actorDeviceID != "" {
			var ok bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_devices
				WHERE user_id=$1 AND device_id=$2 AND confirmed_at IS NOT NULL AND revoked_at IS NULL)`,
				userID, actorDeviceID).Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return ErrSpaceForbidden
			}
		}
		updated, err := scanDeviceConfirmation(tx.QueryRowContext(ctx, `UPDATE account_device_confirmations
			SET state='refused'
			WHERE id=$1 AND user_id=$2 AND state='pending'
			RETURNING `+deviceConfirmationCols, confirmationID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConfirmationNotFound
		}
		if err != nil {
			return err
		}
		ended, err = endSessionsTx(ctx, tx, `DELETE FROM sessions
			WHERE user_id=$1 AND device_id=$2 AND device_confirmed_at IS NULL
			RETURNING token_hash`, userID, updated.TargetDeviceID)
		if err != nil {
			return err
		}
		conf = updated
		return nil
	})
	return conf, ended, err
}

func (db *Database) ListDeviceConfirmations(ctx context.Context, userID string) ([]DeviceConfirmation, error) {
	out := []DeviceConfirmation{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE account_device_confirmations SET state='expired'
			WHERE user_id=$1 AND state='pending' AND expires_at<=now()`, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+deviceConfirmationCols+`
			FROM account_device_confirmations
			WHERE user_id=$1
			ORDER BY created_at DESC LIMIT 50`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanDeviceConfirmation(rows)
			if err != nil {
				return err
			}
			out = append(out, *item)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) ListDeviceRevocations(ctx context.Context, userID string) ([]DeviceRevocation, error) {
	out := []DeviceRevocation{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT user_id,device_id,revoked_by_device_id,signed_note,revoked_at
			FROM account_device_revocations
			WHERE user_id=$1 ORDER BY revoked_at DESC LIMIT 100`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r DeviceRevocation
			if err := rows.Scan(&r.UserID, &r.DeviceID, &r.RevokedByDeviceID, &r.SignedNote, &r.RevokedAt); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) RemoveDevice(ctx context.Context, userID, actorDeviceID, targetDeviceID, signedNote string) (RemoveDeviceResult, error) {
	actorDeviceID = strings.ToLower(strings.TrimSpace(actorDeviceID))
	targetDeviceID = strings.ToLower(strings.TrimSpace(targetDeviceID))
	signedNote = strings.TrimSpace(signedNote)
	if !ValidDeviceID(targetDeviceID) {
		return RemoveDeviceResult{}, ErrDeviceNotFound
	}
	result := RemoveDeviceResult{DeviceID: targetDeviceID, AffectedBotIDs: []string{}}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		if actorDeviceID != "" {
			var actorJKT string
			err := tx.QueryRowContext(ctx, `SELECT user_present_jkt FROM account_devices
				WHERE user_id=$1 AND device_id=$2 AND confirmed_at IS NOT NULL AND revoked_at IS NULL`, userID, actorDeviceID).Scan(&actorJKT)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if actorJKT != "" || signedNote != "" {
				if _, err := security.VerifySignedRecord(signedNote, security.DomainDeviceRevoke, DeviceRevokeSignPayload(targetDeviceID), actorJKT); err != nil {
					return ErrInvalidSignedRecord
				}
			}
		} else if signedNote != "" {
			return ErrInvalidSignedRecord
		}

		err := tx.QueryRowContext(ctx, `UPDATE account_devices
			SET revoked_at=now(), remote_control=false, is_main=false
			WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NULL
			RETURNING session_id`, userID, targetDeviceID).Scan(&result.SessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceNotFound
		}
		if err != nil {
			return err
		}
		result.EndedSessions, err = endSessionsTx(ctx, tx, `DELETE FROM sessions
			WHERE user_id=$1 AND (
				device_id=$2
				OR ($3<>'' AND (misty_session_public_id(token_hash)=$3
					OR parent_hash IN (SELECT token_hash FROM sessions WHERE user_id=$1 AND misty_session_public_id(token_hash)=$3)))
			)
			RETURNING token_hash`, userID, targetDeviceID, result.SessionID)
		if err != nil {
			return err
		}
		result.SignedOut = len(result.EndedSessions) > 0

		if _, err := tx.ExecContext(ctx, `INSERT INTO account_device_revocations(user_id,device_id,revoked_by_device_id,signed_note,revoked_at)
			VALUES($1,$2,$3,$4,now())
			ON CONFLICT(user_id,device_id) DO UPDATE SET
				revoked_by_device_id=EXCLUDED.revoked_by_device_id,
				signed_note=EXCLUDED.signed_note,
				revoked_at=now()`, userID, targetDeviceID, actorDeviceID, signedNote); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE account_device_confirmations SET state='refused'
			WHERE user_id=$1 AND target_device_id=$2 AND state='pending'`, userID, targetDeviceID); err != nil {
			return err
		}
		qRes, err := tx.ExecContext(ctx, `UPDATE owner_queued_messages
			SET state='refused', refusal='Choose a device'
			WHERE owner_user_id=$1 AND target_device_id=$2 AND state='waiting'`, userID, targetDeviceID)
		if err != nil {
			return err
		}
		result.RefusedQueueCnt, _ = qRes.RowsAffected()

		rows, err := tx.QueryContext(ctx, `SELECT id FROM owner_bots
			WHERE owner_user_id=$1 AND signed_by_device_id=$2 AND archived_at IS NULL
			ORDER BY id`, userID, targetDeviceID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var botID string
			if err := rows.Scan(&botID); err != nil {
				rows.Close()
				return err
			}
			result.AffectedBotIDs = append(result.AffectedBotIDs, botID)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		return notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID: userID, Topic: AccountTopicDeviceRevoked, ID: targetDeviceID,
		})
	})
	return result, err
}
