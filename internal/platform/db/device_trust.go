package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"

	"github.com/misty-org/misty-server/internal/devicetrust"
)

const RecoveryKeyDomain = "misty.recovery-key.v1"

var (
	ErrDeviceUntrusted   = errors.New("device can't be confirmed that way")
	ErrRecoveryKeyExists = errors.New("account already has a recovery key")
)

type RosterDevice struct {
	UserID               string `json:"user_id"`
	DeviceID             string `json:"device_id"`
	PublicKey            string `json:"public_key"`
	Certificate          []byte `json:"certificate"`
	CertificateSignature []byte `json:"certificate_signature"`
}

type ProjectKeyState struct {
	Epoch           int64             `json:"epoch"`
	MinEpoch        int64             `json:"min_epoch"`
	RotationPending bool              `json:"rotation_pending"`
	Genesis         string            `json:"genesis"`
	Generation      int64             `json:"generation"`
	GenerationEpoch int64             `json:"generation_epoch"`
	RestartedFrom   int64             `json:"restarted_from"`
	RestartSig      []byte            `json:"restart_signature"`
	Roster          []RosterDevice    `json:"roster"`
	RecoveryKeys    map[string][]byte `json:"recovery_keys"`
}

func RecoveryKeyRecord(userID string, signingKey, sealingKey []byte) []byte {
	buf := []byte{}
	for _, part := range [][]byte{[]byte(RecoveryKeyDomain), []byte(userID), signingKey, sealingKey} {
		buf = binary.BigEndian.AppendUint32(buf, uint32(len(part)))
		buf = append(buf, part...)
	}
	return buf
}

func confirmedDeviceKeyTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) ([]byte, error) {
	key, confirmed, err := deviceKeyTx(ctx, tx, userID, deviceID)
	if err != nil {
		return nil, err
	}
	if key == nil || !confirmed {
		return nil, ErrDeviceUntrusted
	}
	return key, nil
}

func (db *Database) ConfirmAccountDevice(ctx context.Context, actorID string, certificate, signature []byte) error {
	cert, err := devicetrust.Decode(certificate)
	if err != nil || cert.UserID != actorID {
		return ErrDeviceUntrusted
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, actorID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "devices:"+actorID); err != nil {
			return err
		}
		target, _, err := deviceKeyTx(ctx, tx, actorID, cert.DeviceID)
		if err != nil {
			return err
		}
		if target == nil || !bytes.Equal(target, cert.PublicKey) {
			return ErrDeviceUntrusted
		}
		var signer []byte
		switch cert.SignerKind {
		case devicetrust.SignerSelf:
			var others bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_devices WHERE user_id=$1 AND confirmed_at IS NOT NULL)
				OR EXISTS(SELECT 1 FROM account_recovery_keys WHERE user_id=$1)`, actorID).Scan(&others); err != nil {
				return err
			}
			if others {
				return ErrDeviceUntrusted
			}
			signer = cert.PublicKey
		case devicetrust.SignerDevice:
			if signer, err = confirmedDeviceKeyTx(ctx, tx, actorID, cert.SignerID); err != nil {
				return err
			}
		case devicetrust.SignerRecovery:
			err := tx.QueryRowContext(ctx, `SELECT signing_key FROM account_recovery_keys WHERE user_id=$1`, actorID).Scan(&signer)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrDeviceUntrusted
			}
			if err != nil {
				return err
			}
		}
		if !devicetrust.Verify(signer, certificate, signature) {
			return ErrDeviceUntrusted
		}
		res, err := tx.ExecContext(ctx, `UPDATE account_devices SET confirmed_at=now(),certificate=$3,certificate_signature=$4,confirmed_by=$5
			WHERE user_id=$1 AND device_id=$2 AND endpoint_id=$6`, actorID, cert.DeviceID, certificate, signature,
			cert.SignerKind+":"+cert.SignerID, hex.EncodeToString(cert.PublicKey))
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed != 1 {
			return ErrDeviceUntrusted
		}
		return nil
	})
}

func (db *Database) SetRecoveryKey(ctx context.Context, actorID, deviceID string, signingKey, sealingKey, signature []byte) error {
	if len(signingKey) != 32 || len(sealingKey) != 32 {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, actorID); err != nil {
			return err
		}
		key, err := confirmedDeviceKeyTx(ctx, tx, actorID, deviceID)
		if err != nil {
			return err
		}
		if !devicetrust.Verify(key, RecoveryKeyRecord(actorID, signingKey, sealingKey), signature) {
			return ErrDeviceUntrusted
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO account_recovery_keys(user_id,signing_key,sealing_key) VALUES($1,$2,$3)
			ON CONFLICT(user_id) DO UPDATE SET signing_key=EXCLUDED.signing_key,sealing_key=EXCLUDED.sealing_key,created_at=now()`,
			actorID, signingKey, sealingKey)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM account_sealed_project_keys WHERE user_id=$1`, actorID)
		return err
	})
}

func (db *Database) RecoverySealingKey(ctx context.Context, actorID string) ([]byte, error) {
	var key []byte
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT sealing_key FROM account_recovery_keys WHERE user_id=$1`, actorID).Scan(&key)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceNotFound
		}
		return err
	})
	return key, err
}

func (db *Database) PutSealedProjectKey(ctx context.Context, actorID, projectID string, epoch int64, sealed []byte) error {
	if epoch < 0 || len(sealed) == 0 || len(sealed) > 1024 {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO account_sealed_project_keys(user_id,project_id,epoch,sealed) VALUES($1,$2,$3,$4)
			ON CONFLICT(user_id,project_id,epoch) DO NOTHING`, actorID, projectID, epoch, sealed)
		return err
	})
}

type SealedProjectKey struct {
	ProjectID string `json:"project_id"`
	Epoch     int64  `json:"epoch"`
	Sealed    []byte `json:"sealed"`
}

func (db *Database) SealedProjectKeys(ctx context.Context, actorID string) ([]SealedProjectKey, error) {
	keys := []SealedProjectKey{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT k.project_id,k.epoch,k.sealed FROM account_sealed_project_keys k
			JOIN project_members m ON m.project_id=k.project_id AND m.user_id=k.user_id
			WHERE k.user_id=$1 ORDER BY k.project_id,k.epoch LIMIT 10000`, actorID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key SealedProjectKey
			if err := rows.Scan(&key.ProjectID, &key.Epoch, &key.Sealed); err != nil {
				return err
			}
			keys = append(keys, key)
		}
		return rows.Err()
	})
	return keys, err
}

func projectRosterTx(ctx context.Context, tx *sql.Tx, projectID string) ([]RosterDevice, error) {
	rows, err := tx.QueryContext(ctx, `SELECT d.user_id,d.device_id,d.endpoint_id,d.certificate,d.certificate_signature
		FROM project_members m
		JOIN space_members s ON s.space_id=m.space_id AND s.user_id=m.user_id
		JOIN account_devices d ON d.user_id=m.user_id AND d.confirmed_at IS NOT NULL
		WHERE m.project_id=$1 ORDER BY d.user_id,d.device_id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roster := []RosterDevice{}
	for rows.Next() {
		var device RosterDevice
		if err := rows.Scan(&device.UserID, &device.DeviceID, &device.PublicKey, &device.Certificate, &device.CertificateSignature); err != nil {
			return nil, err
		}
		roster = append(roster, device)
	}
	return roster, rows.Err()
}

func (db *Database) ProjectKeys(ctx context.Context, actorID, projectID string) (ProjectKeyState, error) {
	state := ProjectKeyState{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := projectMemberTx(ctx, tx, projectID, actorID); err != nil {
			return err
		}
		var genesisUser, genesisDevice string
		if err := tx.QueryRowContext(ctx, `SELECT epoch,min_epoch,rotation_pending,genesis_user_id,genesis_device_id,
			generation,generation_epoch,restarted_from_epoch,restart_signature FROM project_key_state WHERE project_id=$1`,
			projectID).Scan(&state.Epoch, &state.MinEpoch, &state.RotationPending, &genesisUser, &genesisDevice,
			&state.Generation, &state.GenerationEpoch, &state.RestartedFrom, &state.RestartSig); err != nil {
			return err
		}
		if genesisDevice != "" {
			state.Genesis = genesisUser + "/" + genesisDevice
		}
		var err error
		if state.Roster, err = projectRosterTx(ctx, tx, projectID); err != nil {
			return err
		}
		state.RecoveryKeys = map[string][]byte{}
		rows, err := tx.QueryContext(ctx, `SELECT r.user_id,r.signing_key FROM account_recovery_keys r
			JOIN project_members m ON m.user_id=r.user_id AND m.project_id=$1`, projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var user string
			var key []byte
			if err := rows.Scan(&user, &key); err != nil {
				return err
			}
			state.RecoveryKeys[user] = key
		}
		return rows.Err()
	})
	return state, err
}
