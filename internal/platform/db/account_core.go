package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	CoreModelsFree        = "free"
	CoreModelsFull        = "full"
	CoreChargeChat        = "chat"
	CoreChargeTranscribe  = "transcription"
	coreCreditIDMaxLength = 128
	coreChargeKeyMaxLen   = 200
)

var (
	ErrCoreCreditConflict = errors.New("core_credit_conflict")
	ErrCoreInvalid        = errors.New("core_invalid")
)

type CoreAccess struct {
	FullModels bool
	Paid       bool
}

func (a CoreAccess) MayUsePaid() bool { return a.FullModels && a.Paid }

type coreLedger struct {
	spent, fromAllowance, credit int64
}

func usagePeriodStartTx(ctx context.Context, tx *sql.Tx, userID string) (time.Time, error) {
	var start time.Time
	err := tx.QueryRowContext(ctx, `SELECT misty_usage_period((SELECT period_anchor FROM account_controls WHERE user_id=$1), now())::timestamp AT TIME ZONE 'UTC'`,
		userID).Scan(&start)
	return start, err
}

func coreLedgerTx(ctx context.Context, tx *sql.Tx, userID string, start time.Time) (coreLedger, error) {
	var ledger coreLedger
	err := tx.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT sum(cents) FROM account_core_charges WHERE user_id=$1 AND created_at>=$2),0)::bigint,
		COALESCE((SELECT sum(from_allowance) FROM account_core_charges WHERE user_id=$1 AND created_at>=$2),0)::bigint,
		(COALESCE((SELECT sum(cents) FROM account_core_credits WHERE user_id=$1),0)
		 - COALESCE((SELECT sum(from_credit) FROM account_core_charges WHERE user_id=$1),0))::bigint`,
		userID, start).Scan(&ledger.spent, &ledger.fromAllowance, &ledger.credit)
	return ledger, err
}

func allowanceLeft(allowance *int64, used int64) *int64 {
	if allowance == nil {
		return nil
	}
	left := max(*allowance-used, 0)
	return &left
}

func fillAccountMeteringTx(ctx context.Context, tx *sql.Tx, userID string, limits AccountLimits, use *AccountUse) error {
	start, err := usagePeriodStartTx(ctx, tx, userID)
	if err != nil {
		return err
	}
	ledger, err := coreLedgerTx(ctx, tx, userID, start)
	if err != nil {
		return err
	}
	use.CoreSpentCents = ledger.spent
	use.CoreAllowanceLeftCents = allowanceLeft(limits.CoreAllowanceCents, ledger.fromAllowance)
	use.CoreCreditCents = ledger.credit
	use.CallSeconds, err = callSecondsTx(ctx, tx, userID, start)
	return err
}

func (db *Database) AccountUsage(ctx context.Context, userID string) (AccountUse, error) {
	account, err := db.OperatorAccountByID(ctx, userID)
	return account.Usage, err
}

func (db *Database) AddCoreCredit(ctx context.Context, userID, id string, cents int64) error {
	if id == "" || len(id) > coreCreditIDMaxLength || cents <= 0 {
		return ErrCoreInvalid
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if err := requireActiveAccountTx(ctx, tx, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_core_credits(user_id,id,cents) VALUES($1,$2,$3)
			ON CONFLICT(user_id,id) DO NOTHING`, userID, id, cents); err != nil {
			return err
		}
		var stored int64
		if err := tx.QueryRowContext(ctx, `SELECT cents FROM account_core_credits WHERE user_id=$1 AND id=$2`, userID, id).Scan(&stored); err != nil {
			return err
		}
		if stored != cents {
			return ErrCoreCreditConflict
		}
		return nil
	})
}

func (db *Database) ChargeCore(ctx context.Context, userID, kind, key string, cents int64) error {
	if (kind != CoreChargeChat && kind != CoreChargeTranscribe) || key == "" || len(key) > coreChargeKeyMaxLen || cents < 0 {
		return ErrCoreInvalid
	}
	if cents == 0 {
		return nil
	}
	return db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "core:ledger:"+userID); err != nil {
			return err
		}
		var charged bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_core_charges WHERE user_id=$1 AND key=$2)`,
			userID, key).Scan(&charged); err != nil || charged {
			return err
		}
		limits, _, err := accountControlsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		fromAllowance := cents
		if limits.CoreAllowanceCents != nil {
			start, err := usagePeriodStartTx(ctx, tx, userID)
			if err != nil {
				return err
			}
			ledger, err := coreLedgerTx(ctx, tx, userID, start)
			if err != nil {
				return err
			}
			fromAllowance = min(cents, *allowanceLeft(limits.CoreAllowanceCents, ledger.fromAllowance))
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO account_core_charges(user_id,key,kind,cents,from_allowance,from_credit)
			VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(user_id,key) DO NOTHING`,
			userID, key, kind, cents, fromAllowance, cents-fromAllowance)
		return err
	})
}

func (db *Database) CoreAccessFor(ctx context.Context, userID string) (CoreAccess, error) {
	var access CoreAccess
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		limits, _, err := accountControlsTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if limits.CoreModels != nil && *limits.CoreModels == CoreModelsFree {
			return nil
		}
		access.FullModels = true
		if limits.CoreAllowanceCents == nil {
			access.Paid = true
			return nil
		}
		start, err := usagePeriodStartTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		ledger, err := coreLedgerTx(ctx, tx, userID, start)
		if err != nil {
			return err
		}
		access.Paid = *allowanceLeft(limits.CoreAllowanceCents, ledger.fromAllowance) > 0 || ledger.credit > 0
		return nil
	})
	return access, err
}
