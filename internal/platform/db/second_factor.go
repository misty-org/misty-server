package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	SecondFactorChallengeTTL      = 5 * time.Minute
	SecondFactorChallengeAttempts = 5
)

var ErrSecondFactorChallenge = errors.New("second factor challenge expired or used up")

type SecondFactorState struct {
	Sealed    []byte
	Confirmed bool
	LastStep  int64
}

func (db *Database) SecondFactor(ctx context.Context, userID string) (SecondFactorState, bool, error) {
	var state SecondFactorState
	found := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT totp_sealed,confirmed_at IS NOT NULL,last_step FROM account_second_factors WHERE user_id=$1`,
			userID).Scan(&state.Sealed, &state.Confirmed, &state.LastStep)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	})
	return state, found, err
}

func (db *Database) StartSecondFactor(ctx context.Context, userID string, sealed []byte) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		var confirmed bool
		err := tx.QueryRowContext(ctx, `SELECT confirmed_at IS NOT NULL FROM account_second_factors WHERE user_id=$1`, userID).Scan(&confirmed)
		if err == nil && confirmed {
			return ErrSpaceConflict
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO account_second_factors(user_id,totp_sealed) VALUES($1,$2)
			ON CONFLICT(user_id) DO UPDATE SET totp_sealed=EXCLUDED.totp_sealed,last_step=0,created_at=now()`, userID, Bytes(sealed))
		return err
	})
}

func (db *Database) UseSecondFactorStep(ctx context.Context, userID string, step int64, confirm bool, backupHashes []string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE account_second_factors SET last_step=$2,
			confirmed_at=CASE WHEN $3 THEN COALESCE(confirmed_at,now()) ELSE confirmed_at END
			WHERE user_id=$1 AND last_step<$2`, userID, step, confirm)
		if err != nil {
			return err
		}
		if changed, _ := res.RowsAffected(); changed != 1 {
			return ErrSecondFactorChallenge
		}
		if len(backupHashes) == 0 {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_backup_codes WHERE user_id=$1`, userID); err != nil {
			return err
		}
		for _, hash := range backupHashes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_backup_codes(user_id,code_hash) VALUES($1,$2)`, userID, hash); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *Database) UseBackupCode(ctx context.Context, userID, hash string) (bool, error) {
	used := false
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE account_backup_codes SET used_at=now() WHERE user_id=$1 AND code_hash=$2 AND used_at IS NULL`, userID, hash)
		if err != nil {
			return err
		}
		changed, _ := res.RowsAffected()
		used = changed == 1
		return nil
	})
	return used, err
}

func (db *Database) ReplaceBackupCodes(ctx context.Context, userID string, hashes []string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_backup_codes WHERE user_id=$1`, userID); err != nil {
			return err
		}
		for _, hash := range hashes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO account_backup_codes(user_id,code_hash) VALUES($1,$2)`, userID, hash); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *Database) RemoveSecondFactor(ctx context.Context, userID string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_backup_codes WHERE user_id=$1`, userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM account_second_factors WHERE user_id=$1`, userID)
		return err
	})
}

func (db *Database) CreateSecondFactorChallenge(ctx context.Context, idHash, userID, jkt string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM second_factor_challenges WHERE user_id=$1 OR expires_at<now()`, userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO second_factor_challenges(id_hash,user_id,expires_at,dpop_jkt) VALUES($1,$2,$3,$4)`,
			idHash, userID, time.Now().Add(SecondFactorChallengeTTL), jkt)
		return err
	})
}

func (db *Database) TakeSecondFactorChallenge(ctx context.Context, idHash string) (string, string, error) {
	var userID, jkt string
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `UPDATE second_factor_challenges SET attempts=attempts+1
			WHERE id_hash=$1 AND expires_at>now() AND attempts<$2 RETURNING user_id,dpop_jkt`, idHash, SecondFactorChallengeAttempts).
			Scan(&userID, &jkt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSecondFactorChallenge
		}
		return err
	})
	return userID, jkt, err
}

func (db *Database) FinishSecondFactorChallenge(ctx context.Context, idHash string) error {
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM second_factor_challenges WHERE id_hash=$1`, idHash)
		return err
	})
}
