package db

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"

	"github.com/misty-org/misty-server/internal/devicetrust"
)

const (
	maxKeyPackagesPerDevice = 64
	maxMLSMessagesPage      = 200
	maxWelcomesPerCommit    = 256
)

var (
	ErrNoKeyPackage = errors.New("that device has no key package left")
	ErrEpochStale   = errors.New("the project's key moved on")
	ErrEpochRefused = errors.New("sealed under a key the project no longer accepts")
	ErrKeyGroupHeld = errors.New("a device in the project's key group can still add this one")
)

const KeyRestartDomain = "misty.project-key-restart.v1"

type KeyRestart struct {
	Generation int64  `json:"generation"`
	Epoch      int64  `json:"epoch"`
	History    []byte `json:"history"`
	Signature  []byte `json:"signature"`
}

func KeyRestartRecord(userID, projectID, deviceID string, deviceKey []byte, generation, epoch, previousEpoch int64) []byte {
	buf := []byte{}
	for _, part := range [][]byte{[]byte(KeyRestartDomain), []byte(userID), []byte(projectID), []byte(deviceID), deviceKey} {
		buf = binary.BigEndian.AppendUint32(buf, uint32(len(part)))
		buf = append(buf, part...)
	}
	for _, n := range []int64{generation, epoch, previousEpoch} {
		buf = binary.BigEndian.AppendUint64(buf, uint64(n))
	}
	return buf
}

type MLSWelcome struct {
	UserID   string `json:"user_id"`
	DeviceID string `json:"device_id"`
	Payload  []byte `json:"payload"`
}

type MLSMessage struct {
	ID             int64  `json:"id"`
	Kind           string `json:"kind"`
	Epoch          int64  `json:"epoch"`
	SenderUserID   string `json:"sender_user_id"`
	SenderDeviceID string `json:"sender_device_id"`
	Payload        []byte `json:"payload"`
}

type MLSCommit struct {
	Epoch    int64        `json:"epoch"`
	Commit   []byte       `json:"commit"`
	Welcomes []MLSWelcome `json:"welcomes"`
	History  []byte       `json:"history"`
}

func rosterHasTx(ctx context.Context, tx *sql.Tx, projectID, userID, deviceID string) (bool, error) {
	var present bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_members m
		JOIN space_members s ON s.space_id=m.space_id AND s.user_id=m.user_id
		JOIN account_devices d ON d.user_id=m.user_id AND d.device_id=$3 AND d.confirmed_at IS NOT NULL
		WHERE m.project_id=$1 AND m.user_id=$2)`, projectID, userID, deviceID).Scan(&present)
	return present, err
}

func requireInRosterTx(ctx context.Context, tx *sql.Tx, projectID, userID, deviceID string) error {
	present, err := rosterHasTx(ctx, tx, projectID, userID, deviceID)
	if err != nil {
		return err
	}
	if !present {
		return ErrProjectNotFound
	}
	return nil
}

func (db *Database) PublishKeyPackages(ctx context.Context, actorID, deviceID string, packages [][]byte) error {
	if len(packages) == 0 || len(packages) > maxKeyPackagesPerDevice {
		return ErrSpaceInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := confirmedDeviceKeyTx(ctx, tx, actorID, deviceID); err != nil {
			return err
		}
		var held int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM device_key_packages WHERE user_id=$1 AND device_id=$2`, actorID, deviceID).Scan(&held); err != nil {
			return err
		}
		if held+len(packages) > maxKeyPackagesPerDevice {
			return ErrSpaceLimit
		}
		for _, pkg := range packages {
			if len(pkg) == 0 || len(pkg) > 16384 {
				return ErrSpaceInvalid
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO device_key_packages(user_id,device_id,package) VALUES($1,$2,$3)`, actorID, deviceID, pkg); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *Database) ClaimKeyPackage(ctx context.Context, actorID, actorDeviceID, projectID, userID, deviceID string) ([]byte, error) {
	var pkg []byte
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireInRosterTx(ctx, tx, projectID, actorID, actorDeviceID); err != nil {
			return err
		}
		if err := requireInRosterTx(ctx, tx, projectID, userID, deviceID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `DELETE FROM device_key_packages WHERE id=(
			SELECT id FROM device_key_packages WHERE user_id=$1 AND device_id=$2 ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED)
			RETURNING package`, userID, deviceID).Scan(&pkg)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoKeyPackage
		}
		return err
	})
	return pkg, err
}

func (db *Database) ClaimProjectGenesis(ctx context.Context, actorID, deviceID, projectID string) (bool, error) {
	var mine bool
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireInRosterTx(ctx, tx, projectID, actorID, deviceID); err != nil {
			return err
		}
		var user, device string
		var epoch int64
		if err := tx.QueryRowContext(ctx, `UPDATE project_key_state SET genesis_user_id=$2,genesis_device_id=$3,updated_at=now()
			WHERE project_id=$1 AND genesis_device_id='' AND epoch=0 RETURNING genesis_user_id,genesis_device_id,epoch`,
			projectID, actorID, deviceID).Scan(&user, &device, &epoch); err == nil {
			mine = true
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT genesis_user_id,genesis_device_id FROM project_key_state WHERE project_id=$1`,
			projectID).Scan(&user, &device); err != nil {
			return err
		}
		mine = user == actorID && device == deviceID
		return nil
	})
	return mine, err
}

func (db *Database) PostProjectCommit(ctx context.Context, actorID, deviceID, projectID string, commit MLSCommit) (int64, error) {
	if len(commit.Commit) == 0 || len(commit.Commit) > 1<<20 || len(commit.Welcomes) > maxWelcomesPerCommit ||
		len(commit.History) == 0 || len(commit.History) > 1024 {
		return 0, ErrSpaceInvalid
	}
	var next int64
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireInRosterTx(ctx, tx, projectID, actorID, deviceID); err != nil {
			return err
		}
		var epoch int64
		var genesis string
		if err := tx.QueryRowContext(ctx, `SELECT epoch,genesis_device_id FROM project_key_state WHERE project_id=$1 FOR UPDATE`,
			projectID).Scan(&epoch, &genesis); err != nil {
			return err
		}
		if epoch != commit.Epoch || genesis == "" {
			return ErrEpochStale
		}
		next = epoch + 1
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_mls_messages(project_id,kind,epoch,sender_user_id,sender_device_id,payload)
			VALUES($1,'commit',$2,$3,$4,$5)`, projectID, epoch, actorID, deviceID, commit.Commit); err != nil {
			return err
		}
		for _, welcome := range commit.Welcomes {
			if len(welcome.Payload) == 0 || len(welcome.Payload) > 1<<20 {
				return ErrSpaceInvalid
			}
			if err := requireInRosterTx(ctx, tx, projectID, welcome.UserID, welcome.DeviceID); err != nil {
				return ErrSpaceInvalid
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO project_mls_messages(project_id,kind,epoch,sender_user_id,sender_device_id,
				recipient_user_id,recipient_device_id,payload) VALUES($1,'welcome',$2,$3,$4,$5,$6,$7)`,
				projectID, next, actorID, deviceID, welcome.UserID, welcome.DeviceID, welcome.Payload); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_epoch_history(project_id,epoch,sealed) VALUES($1,$2,$3)`,
			projectID, next, commit.History); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_key_state SET epoch=$2,
			rotation_pending=CASE WHEN $2>=min_epoch THEN false ELSE rotation_pending END,updated_at=now() WHERE project_id=$1`,
			projectID, next); err != nil {
			return err
		}
		var spaceID string
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM space_projects WHERE id=$1`, projectID).Scan(&spaceID); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, actorID, "project.keys", projectID, map[string]any{"project_id": projectID, "epoch": next})
		return err
	})
	return next, err
}

func (db *Database) ProjectMLSMessages(ctx context.Context, actorID, deviceID, projectID string, since int64) ([]MLSMessage, error) {
	messages := []MLSMessage{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireInRosterTx(ctx, tx, projectID, actorID, deviceID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,kind,epoch,sender_user_id,sender_device_id,payload FROM project_mls_messages
			WHERE project_id=$1 AND id>$2 AND (kind='commit' OR (recipient_user_id=$3 AND recipient_device_id=$4))
			ORDER BY id LIMIT $5`, projectID, since, actorID, deviceID, maxMLSMessagesPage)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var message MLSMessage
			if err := rows.Scan(&message.ID, &message.Kind, &message.Epoch, &message.SenderUserID, &message.SenderDeviceID, &message.Payload); err != nil {
				return err
			}
			messages = append(messages, message)
		}
		return rows.Err()
	})
	return messages, err
}

func (db *Database) ProjectEpochHistory(ctx context.Context, actorID, deviceID, projectID string, upTo int64) (map[int64][]byte, error) {
	history := map[int64][]byte{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireInRosterTx(ctx, tx, projectID, actorID, deviceID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT epoch,sealed FROM project_epoch_history WHERE project_id=$1 AND epoch<=$2 ORDER BY epoch`, projectID, upTo)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var epoch int64
			var sealed []byte
			if err := rows.Scan(&epoch, &sealed); err != nil {
				return err
			}
			history[epoch] = sealed
		}
		return rows.Err()
	})
	return history, err
}

func requireWritableEpochTx(ctx context.Context, tx *sql.Tx, projectID string, epoch uint64) error {
	var current, minimum int64
	if err := tx.QueryRowContext(ctx, `SELECT epoch,min_epoch FROM project_key_state WHERE project_id=$1`, projectID).Scan(&current, &minimum); err != nil {
		return err
	}
	if int64(epoch) < minimum || int64(epoch) > current {
		return ErrEpochRefused
	}
	return nil
}

func liveKeyHoldersTx(ctx context.Context, tx *sql.Tx, projectID string, generationEpoch int64) (int, error) {
	var held int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
			SELECT genesis_user_id AS user_id, genesis_device_id AS device_id FROM project_key_state
			WHERE project_id=$1 AND genesis_device_id<>''
			UNION
			SELECT recipient_user_id, recipient_device_id FROM project_mls_messages
			WHERE project_id=$1 AND kind='welcome' AND epoch>$2
		) h
		JOIN project_members m ON m.project_id=$1 AND m.user_id=h.user_id
		JOIN space_members s ON s.space_id=m.space_id AND s.user_id=m.user_id
		JOIN account_devices d ON d.user_id=h.user_id AND d.device_id=h.device_id AND d.confirmed_at IS NOT NULL`,
		projectID, generationEpoch).Scan(&held)
	return held, err
}

func (db *Database) RestartProjectKeys(ctx context.Context, actorID, deviceID, projectID string, restart KeyRestart) (int64, error) {
	if len(restart.History) == 0 || len(restart.History) > 1024 || len(restart.Signature) != 64 {
		return 0, ErrSpaceInvalid
	}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, actorID); err != nil {
			return err
		}
		member, err := projectMemberTx(ctx, tx, projectID, actorID)
		if err != nil {
			return err
		}
		if err := requireInRosterTx(ctx, tx, projectID, actorID, deviceID); err != nil {
			return err
		}
		deviceKey, err := confirmedDeviceKeyTx(ctx, tx, actorID, deviceID)
		if err != nil {
			return err
		}
		var epoch, minEpoch, generation, generationEpoch int64
		var genesis string
		if err := tx.QueryRowContext(ctx, `SELECT epoch,min_epoch,generation,generation_epoch,genesis_device_id
			FROM project_key_state WHERE project_id=$1 FOR UPDATE`, projectID).Scan(&epoch, &minEpoch, &generation, &generationEpoch, &genesis); err != nil {
			return err
		}
		if genesis == "" {
			return ErrSpaceInvalid
		}
		base := max(epoch+1, minEpoch)
		if restart.Generation != generation+1 || restart.Epoch != base {
			return ErrEpochStale
		}
		var recoveryKey []byte
		err = tx.QueryRowContext(ctx, `SELECT signing_key FROM account_recovery_keys WHERE user_id=$1`, actorID).Scan(&recoveryKey)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrDeviceUntrusted
		}
		if err != nil {
			return err
		}
		record := KeyRestartRecord(actorID, projectID, deviceID, deviceKey, restart.Generation, base, epoch)
		if !devicetrust.Verify(recoveryKey, record, restart.Signature) {
			return ErrDeviceUntrusted
		}
		held, err := liveKeyHoldersTx(ctx, tx, projectID, generationEpoch)
		if err != nil {
			return err
		}
		if held > 0 {
			return ErrKeyGroupHeld
		}
		if member.role != ProjectRoleAdmin {
			var others bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_members m
				JOIN space_members s ON s.space_id=m.space_id AND s.user_id=m.user_id
				JOIN account_devices d ON d.user_id=m.user_id AND d.confirmed_at IS NOT NULL
				WHERE m.project_id=$1 AND m.user_id<>$2)`, projectID, actorID).Scan(&others); err != nil {
				return err
			}
			if others {
				return ErrSpaceForbidden
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_epoch_history(project_id,epoch,sealed) VALUES($1,$2,$3)`,
			projectID, base, restart.History); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_key_state SET generation=$2,generation_epoch=$3,epoch=$3,min_epoch=$3,
			rotation_pending=false,genesis_user_id=$4,genesis_device_id=$5,restarted_from_epoch=$6,restart_signature=$7,updated_at=now()
			WHERE project_id=$1`, projectID, restart.Generation, base, actorID, deviceID, epoch, restart.Signature); err != nil {
			return err
		}
		if err := recordAuditTx(ctx, tx, member.spaceID, actorID, "project.keys_restarted", actorID, projectID); err != nil {
			return err
		}
		_, err = recordSpaceEventTx(ctx, tx, member.spaceID, actorID, "project.keys", projectID, map[string]any{"project_id": projectID, "epoch": base})
		return err
	})
	if err != nil {
		return 0, err
	}
	return restart.Epoch, nil
}
