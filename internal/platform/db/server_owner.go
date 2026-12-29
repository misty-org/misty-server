package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/misty-org/misty-server/internal/platform/config"
)

func ServerOwnerEmail() string {
	return normalizeEmail(config.Getenv("MISTY_OWNER_EMAIL"))
}

func IsServerOwnerEmail(email string) bool {
	owner := ServerOwnerEmail()
	return owner != "" && normalizeEmail(email) == owner
}

func IsServerOwnerAccount(email, provider string) bool {
	return provider == "google" && IsServerOwnerEmail(email)
}

func (db *Database) HasServerOwner(ctx context.Context) (bool, error) {
	var owned bool
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		owned, err = hasServerOwnerTx(ctx, tx)
		return err
	})
	return owned, err
}

func hasServerOwnerTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	var claimed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM server_owner)`).Scan(&claimed); err != nil {
		return false, err
	}
	if claimed {
		return true, nil
	}
	ownerEmail := ServerOwnerEmail()
	if ownerEmail == "" {
		return false, nil
	}
	var legacy bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM users WHERE LOWER(email)=$1 AND provider='google' AND lifecycle_state='active')`,
		ownerEmail,
	).Scan(&legacy); err != nil {
		return false, err
	}
	return legacy, nil
}

func (db *Database) IsServerOwner(ctx context.Context, userID string) (bool, error) {
	return db.IsServerOwnerUser(ctx, userID)
}

func (db *Database) IsServerOwnerUser(ctx context.Context, userID string) (bool, error) {
	var owner bool
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		var err error
		owner, err = IsServerOwnerUserTx(ctx, tx, userID)
		return err
	})
	return owner, err
}

func IsServerOwnerUserTx(ctx context.Context, tx *sql.Tx, userID string) (bool, error) {
	var claimed bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM server_owner so JOIN users u ON u.id=so.user_id WHERE so.user_id=$1 AND u.lifecycle_state='active')`,
		userID,
	).Scan(&claimed); err != nil {
		return false, err
	}
	if claimed {
		return true, nil
	}
	if ServerOwnerEmail() == "" {
		return false, nil
	}
	var email, provider string
	err := tx.QueryRowContext(ctx,
		`SELECT email,provider FROM users WHERE id=$1 AND lifecycle_state='active'`,
		userID,
	).Scan(&email, &provider)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return IsServerOwnerAccount(email, provider), nil
}
