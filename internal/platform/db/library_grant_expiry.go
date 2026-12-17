package db

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

// Adapt Orca's artifact deadline to a revocable grant for one named recipient.
// Grant lifetimes are always calculated by the database, never the device clock.
func validLibraryLifetime(seconds int64) bool {
	switch seconds {
	case 3600, 86400, 604800, 2592000:
		return true
	}
	return false
}

type libraryGrantSlot struct {
	owner, artifact string
	pinned          int64
}

// The restrictive SELECT policy also hides expired rows from UPDATE and DELETE.
// Lift that filter for one recipient and a single mutation, then immediately
// restore it. A nil slot is reserved for the existing recipient account purge.
func retireLibraryGrantsTx(ctx context.Context, tx *sql.Tx, recipient string, slot *libraryGrantSlot) error {
	const set = `SELECT set_config('misty.retiring_library_recipient',$1,true)`
	if _, err := tx.ExecContext(ctx, set, recipient); err != nil {
		return err
	}
	var err error
	if slot == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM personal_library_grants WHERE recipient_id=$1`, recipient)
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE personal_library_grants SET revoked_at=clock_timestamp()
          WHERE recipient_id=$1 AND owner_id=$2 AND artifact_id=$3 AND COALESCE(pinned_version,0)=$4
          AND revoked_at IS NULL AND expires_at<=clock_timestamp()`, recipient, slot.owner, slot.artifact, slot.pinned)
	}
	if err != nil {
		return err
	} // caller rolls back the whole transaction
	_, err = tx.ExecContext(ctx, set, "")
	return err
}

// Only the issuing owner may change a still-active grant. A canceled,
// blocked or expired link is never revived, including after a lock wait.
func (db *Database) UpdateLibraryGrantExpiry(ctx context.Context, owner, grantID string, seconds int64) (LibraryGrant, error) {
	var out LibraryGrant
	if seconds != 0 && !validLibraryLifetime(seconds) {
		return out, ErrLibraryInvalid
	}
	if _, err := uuid.Parse(grantID); err != nil {
		return out, ErrArtifactNotFound
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var recipient string
		err := tx.QueryRowContext(ctx, `SELECT recipient_id FROM personal_library_grants WHERE owner_id=$1 AND id=$2 AND revoked_at IS NULL`, owner, grantID).Scan(&recipient)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrArtifactNotFound
		}
		if err != nil {
			return err
		}
		if err = lockSocialActorsTx(ctx, tx, owner, recipient); err != nil {
			return err
		}
		const match = ` AND g.owner_id=$1 AND g.id=$2`
		if _, err = scanLibraryGrant(tx.QueryRowContext(ctx, grantSelect+match+" FOR UPDATE OF g", owner, grantID)); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE personal_library_grants SET expires_at=clock_timestamp()+NULLIF($3::bigint,0)*interval '1 second'
          WHERE owner_id=$1 AND id=$2 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>clock_timestamp())`, owner, grantID, seconds)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrArtifactNotFound
		}
		out, err = scanLibraryGrant(tx.QueryRowContext(ctx, grantSelect+match, owner, grantID))
		if err != nil {
			return err
		}
		return socialNoticeTx(ctx, tx, []string{owner, recipient}, "library.changed", "")
	})
	return out, err
}
