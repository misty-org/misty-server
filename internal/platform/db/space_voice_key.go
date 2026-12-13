package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/misty-org/misty-server/internal/spaces"
)

var (
	ErrSpaceVoiceKeyMissing = errors.New("voice_key_missing")
	ErrSpaceVoiceLimit      = errors.New("voice_limit_reached")
)

const spaceVoiceKeyColumn = "voice_key_sealed"

func (db *Database) SetSpaceVoiceKey(ctx context.Context, userID, spaceID, key string) error {
	if err := db.RequireSpacePermission(ctx, userID, spaceID, spaces.PermissionAdministrator); err != nil {
		return err
	}
	if _, err := db.GetOrInitSpaceOrchestrator(ctx, userID, spaceID); err != nil {
		return err
	}
	var sealed []byte
	if key != "" {
		var err error
		if sealed, err = db.sealAtRest("space_orchestrators", spaceVoiceKeyColumn, spaceID, []byte(key)); err != nil {
			return err
		}
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_orchestrators SET voice_key_sealed=$2,updated_at=NOW() WHERE space_id=$1`,
			spaceID, sealed); err != nil {
			return err
		}
		_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "orchestrator.updated", spaceID, map[string]any{"space_id": spaceID})
		return err
	})
}

func (db *Database) SpaceVoiceKey(ctx context.Context, userID, spaceID string) (string, error) {
	var sealed []byte
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT voice_key_sealed FROM space_orchestrators WHERE space_id=$1`, spaceID).Scan(&sealed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return "", err
	}
	if sealed == nil {
		return "", ErrSpaceVoiceKeyMissing
	}
	plain, err := db.openAtRest("space_orchestrators", spaceVoiceKeyColumn, spaceID, sealed)
	return string(plain), err
}

func (db *Database) CountSpaceVoiceUse(ctx context.Context, userID, spaceID, kind string) error {
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var limit int
		err := tx.QueryRowContext(ctx, `SELECT voice_turns_per_day FROM space_orchestrators WHERE space_id=$1`, spaceID).Scan(&limit)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceVoiceKeyMissing
		}
		if err != nil {
			return err
		}
		if limit == 0 {
			return ErrSpaceVoiceLimit
		}
		var uses int
		err = tx.QueryRowContext(ctx, `INSERT INTO space_voice_usage(space_id,user_id,day,kind,uses)
			VALUES($1,$2,(NOW() AT TIME ZONE 'UTC')::date,$3,1)
			ON CONFLICT(space_id,user_id,day,kind) DO UPDATE SET uses=space_voice_usage.uses+1
			WHERE space_voice_usage.uses < $4
			RETURNING uses`, spaceID, userID, kind, limit).Scan(&uses)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSpaceVoiceLimit
		}
		return err
	})
}
