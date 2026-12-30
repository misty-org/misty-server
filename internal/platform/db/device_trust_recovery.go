package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

type AccountRecoveryRequest struct {
	ID                string          `json:"id"`
	UserID            string          `json:"user_id"`
	NewDeviceID       string          `json:"new_device_id"`
	NewDeviceName     string          `json:"new_device_name"`
	NewDevicePlatform string          `json:"new_device_platform"`
	UserPresentJKT    string          `json:"user_present_jkt"`
	UserPresentJWK    json.RawMessage `json:"user_present_jwk"`
	BackgroundJKT     string          `json:"background_jkt,omitempty"`
	BackgroundJWK     json.RawMessage `json:"background_jwk,omitempty"`
	State             string          `json:"state"`
	ReadyAt           time.Time       `json:"ready_at"`
	CompletedAt       *time.Time      `json:"completed_at,omitempty"`
	CanceledAt        *time.Time      `json:"canceled_at,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
}

func HashBackupCode(code string) string {
	sum := sha256.Sum256([]byte("misty backup code v1\x00" + strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))))
	return hex.EncodeToString(sum[:])
}

const recoverySelectCols = `id,user_id,new_device_id,new_device_name,new_device_platform,
	user_present_jkt,user_present_jwk,background_jkt,background_jwk,
	state,ready_at,completed_at,canceled_at,created_at`

func scanAccountRecovery(scanner interface{ Scan(...any) error }) (*AccountRecoveryRequest, error) {
	var (
		r           AccountRecoveryRequest
		upJWK       []byte
		bgJWK       []byte
		completedAt sql.NullTime
		canceledAt  sql.NullTime
	)
	if err := scanner.Scan(
		&r.ID, &r.UserID, &r.NewDeviceID, &r.NewDeviceName, &r.NewDevicePlatform,
		&r.UserPresentJKT, &upJWK, &r.BackgroundJKT, &bgJWK,
		&r.State, &r.ReadyAt, &completedAt, &canceledAt, &r.CreatedAt,
	); err != nil {
		return nil, err
	}
	r.UserPresentJWK = json.RawMessage(upJWK)
	if len(bgJWK) > 0 && string(bgJWK) != "{}" {
		r.BackgroundJWK = json.RawMessage(bgJWK)
	}
	if completedAt.Valid {
		t := completedAt.Time.UTC()
		r.CompletedAt = &t
	}
	if canceledAt.Valid {
		t := canceledAt.Time.UTC()
		r.CanceledAt = &t
	}
	return &r, nil
}

func (db *Database) StartLastDeviceRecovery(ctx context.Context, userID, backupCode string, newDevice DeviceKeyPairInput) (*AccountRecoveryRequest, error) {
	newDevice.DeviceID = strings.ToLower(strings.TrimSpace(newDevice.DeviceID))
	newDevice.Name = strings.TrimSpace(newDevice.Name)
	newDevice.Platform = strings.ToLower(strings.TrimSpace(newDevice.Platform))
	if !ValidAccountDevice(AccountDevice{ID: newDevice.DeviceID, Name: newDevice.Name, Platform: newDevice.Platform}) {
		return nil, ErrSpaceInvalid
	}
	if strings.TrimSpace(backupCode) == "" {
		return nil, ErrInvalidBackupCode
	}
	upJKT, upJWK, err := validateDeviceNamedKey(newDevice.UserPresentJKT, newDevice.UserPresentJWK, true)
	if err != nil {
		return nil, err
	}
	bgJKT, bgJWK, err := validateDeviceNamedKey(newDevice.BackgroundJKT, newDevice.BackgroundJWK, false)
	if err != nil {
		return nil, err
	}
	if bgJKT != "" && bgJKT == upJKT {
		return nil, ErrSpaceInvalid
	}

	codeHash := HashBackupCode(backupCode)
	var out *AccountRecoveryRequest
	err = db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		var waiting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_recovery_requests WHERE user_id=$1 AND state='waiting')`,
			userID).Scan(&waiting); err != nil {
			return err
		}
		if waiting {
			return ErrRecoveryConflict
		}
		var revoked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_devices WHERE user_id=$1 AND device_id=$2 AND revoked_at IS NOT NULL)`,
			userID, newDevice.DeviceID).Scan(&revoked); err != nil {
			return err
		}
		if revoked {
			return ErrDeviceRevoked
		}
		res, err := tx.ExecContext(ctx, `UPDATE account_backup_codes SET used_at=now()
			WHERE user_id=$1 AND code_hash=$2 AND used_at IS NULL`, userID, codeHash)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrInvalidBackupCode
		}
		reqID := "rec_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		readyAt := time.Now().UTC().Add(AccountRecoveryWait)
		req, err := scanAccountRecovery(tx.QueryRowContext(ctx, `INSERT INTO account_recovery_requests(
				id,user_id,new_device_id,new_device_name,new_device_platform,
				user_present_jkt,user_present_jwk,background_jkt,background_jwk,
				state,ready_at
			) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'waiting',$10)
			RETURNING `+recoverySelectCols,
			reqID, userID, newDevice.DeviceID, newDevice.Name, newDevice.Platform,
			upJKT, string(upJWK), bgJKT, string(bgJWK), readyAt))
		if err != nil {
			return err
		}
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID:   userID,
			Topic:    AccountTopicRecoveryStarted,
			ID:       req.ID,
			Name:     req.NewDeviceName,
			Platform: req.NewDevicePlatform,
		}); err != nil {
			return err
		}
		out = req
		return nil
	})
	return out, err
}

func (db *Database) ListAccountRecoveries(ctx context.Context, userID string) ([]AccountRecoveryRequest, error) {
	out := []AccountRecoveryRequest{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+recoverySelectCols+`
			FROM account_recovery_requests
			WHERE user_id=$1 ORDER BY created_at DESC LIMIT 20`, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			item, err := scanAccountRecovery(rows)
			if err != nil {
				return err
			}
			out = append(out, *item)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) CompleteLastDeviceRecovery(ctx context.Context, userID, recoveryID string) (*AccountRecoveryRequest, *AccountDevice, error) {
	recoveryID = strings.TrimSpace(recoveryID)
	if recoveryID == "" {
		return nil, nil, ErrRecoveryNotFound
	}
	var (
		outReq *AccountRecoveryRequest
		outDev *AccountDevice
	)
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+userID); err != nil {
			return err
		}
		var ready bool
		var req AccountRecoveryRequest
		var upJWK, bgJWK []byte
		var completedAt, canceledAt sql.NullTime
		err := tx.QueryRowContext(ctx, `SELECT `+recoverySelectCols+`, (ready_at <= now())
			FROM account_recovery_requests
			WHERE id=$1 AND user_id=$2 FOR UPDATE`, recoveryID, userID).
			Scan(&req.ID, &req.UserID, &req.NewDeviceID, &req.NewDeviceName, &req.NewDevicePlatform,
				&req.UserPresentJKT, &upJWK, &req.BackgroundJKT, &bgJWK,
				&req.State, &req.ReadyAt, &completedAt, &canceledAt, &req.CreatedAt, &ready)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRecoveryNotFound
		}
		if err != nil {
			return err
		}
		if req.State != "waiting" {
			return ErrRecoveryNotFound
		}
		if !ready {
			return ErrRecoveryNotReady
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
				revoked_at=NULL,
				last_seen_at=now()
			RETURNING `+accountDeviceColumns,
			userID, req.NewDeviceID, req.NewDeviceName, req.NewDevicePlatform, "recovery:"+recoveryID,
			req.UserPresentJKT, string(upJWK), req.BackgroundJKT, string(bgJWK)))
		if err != nil {
			return err
		}
		if err := markDeviceSessionsConfirmedTx(ctx, tx, userID, req.NewDeviceID, ""); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_controls(user_id,bots_require_reconfirm,bots_changed_at)
			VALUES($1,true,now())
			ON CONFLICT(user_id) DO UPDATE SET bots_require_reconfirm=true, bots_changed_at=now()`, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_bots
			SET requires_reconfirm=true, disabled_at=COALESCE(disabled_at,now()), updated_at=now()
			WHERE owner_user_id=$1 AND archived_at IS NULL`, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE owner_run_passes SET revoked_at=now()
			WHERE owner_user_id=$1 AND revoked_at IS NULL`, userID); err != nil {
			return err
		}
		completed, err := scanAccountRecovery(tx.QueryRowContext(ctx, `UPDATE account_recovery_requests
			SET state='completed', completed_at=now()
			WHERE id=$1 RETURNING `+recoverySelectCols, recoveryID))
		if err != nil {
			return err
		}
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID: userID, Topic: AccountTopicRecoveryCompleted, ID: recoveryID,
		}); err != nil {
			return err
		}
		outReq = completed
		outDev = &storedDev
		return nil
	})
	return outReq, outDev, err
}

func (db *Database) CancelLastDeviceRecovery(ctx context.Context, userID, recoveryID string) (*AccountRecoveryRequest, error) {
	recoveryID = strings.TrimSpace(recoveryID)
	if recoveryID == "" {
		return nil, ErrRecoveryNotFound
	}
	var out *AccountRecoveryRequest
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		req, err := scanAccountRecovery(tx.QueryRowContext(ctx, `UPDATE account_recovery_requests
			SET state='canceled', canceled_at=now()
			WHERE id=$1 AND user_id=$2 AND state='waiting'
			RETURNING `+recoverySelectCols, recoveryID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRecoveryNotFound
		}
		if err != nil {
			return err
		}
		if err := notifyAccountEventTx(ctx, tx, AccountEvent{
			UserID: userID, Topic: AccountTopicRecoveryCanceled, ID: recoveryID,
		}); err != nil {
			return err
		}
		out = req
		return nil
	})
	return out, err
}
