package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

// Grant IDs locate access records. Possession does not authorize a download.
// Recipients see only the selected version and never the source artifact ID.
type LibraryGrant struct {
	ID            string    `json:"id"`
	Owner         string    `json:"owner_id"`
	Recipient     string    `json:"recipient_id"`
	OwnerName     string    `json:"owner_name"`
	RecipientName string    `json:"recipient_name"`
	Pinned        bool      `json:"pinned"`
	Version       int64     `json:"version"`
	Name          string    `json:"name"`
	MIME          string    `json:"mime"`
	Size          int64     `json:"size"`
	Created       time.Time `json:"created_at"`
	Key           string    `json:"-"`
	SHA256        string    `json:"-"`
}

const grantSelect = `SELECT g.id,g.owner_id,g.recipient_id,o.username,r.username,g.pinned_version IS NOT NULL,v.version,
 a.name,a.mime,v.byte_size,g.created_at,v.blob_key,v.sha256
 FROM personal_library_grants g
 JOIN personal_artifacts a ON a.id=g.artifact_id AND a.owner_id=g.owner_id
 JOIN personal_artifact_versions v ON v.artifact_id=a.id AND v.version=COALESCE(g.pinned_version,a.current_version)
 JOIN security_domains d ON d.owner_user_id=g.owner_id AND d.kind='personal' AND d.lifecycle_state='active'
 JOIN library_blobs b ON b.r2_object_key=v.blob_key AND b.security_domain_id=d.id AND b.lifecycle_state='ready'
 JOIN users o ON o.id=g.owner_id AND o.lifecycle_state='active'
 JOIN users r ON r.id=g.recipient_id AND r.lifecycle_state='active'
 WHERE g.revoked_at IS NULL
 AND NOT EXISTS (SELECT 1 FROM user_blocks WHERE (blocker_id,blocked_id) IN ((g.owner_id,g.recipient_id),(g.recipient_id,g.owner_id)))`

func scanLibraryGrant(row interface{ Scan(...any) error }) (LibraryGrant, error) {
	var g LibraryGrant
	err := row.Scan(&g.ID, &g.Owner, &g.Recipient, &g.OwnerName, &g.RecipientName, &g.Pinned, &g.Version, &g.Name, &g.MIME, &g.Size, &g.Created, &g.Key, &g.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return LibraryGrant{}, ErrArtifactNotFound
	}
	return g, err
}

func (db *Database) CreateLibraryGrant(ctx context.Context, actor, id, recipient string, pinned int64) (g LibraryGrant, err error) {
	if actor == recipient || recipient == "" || pinned < 0 {
		return g, ErrLibraryInvalid
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if e := lockSocialActorsTx(ctx, tx, actor, recipient); e != nil {
			return e
		}
		if blocked, e := blockedEitherWayTx(ctx, tx, actor, recipient); e != nil {
			return e
		} else if blocked {
			return ErrArtifactNotFound
		}
		a, e := personalArtifactTx(ctx, tx, actor, id, true)
		if e != nil {
			return e
		}
		if _, e = personalVersionTx(ctx, tx, a, pinned); e != nil {
			return e
		}
		if ok, e := activeUserIDTx(ctx, tx, recipient); e != nil {
			return e
		} else if !ok {
			return ErrArtifactNotFound
		}
		result, e := tx.ExecContext(ctx, `INSERT INTO personal_library_grants(owner_id,artifact_id,recipient_id,pinned_version)
    VALUES($1,$2,$3,NULLIF($4::bigint,0)) ON CONFLICT DO NOTHING`, actor, id, recipient, pinned)
		if e != nil {
			return e
		}
		g, e = scanLibraryGrant(tx.QueryRowContext(ctx, grantSelect+` AND g.owner_id=$1 AND g.artifact_id=$2 AND g.recipient_id=$3 AND COALESCE(g.pinned_version,0)=$4`, actor, id, recipient, pinned))
		if e != nil {
			return e
		}
		changed, e := result.RowsAffected()
		if e != nil || changed == 0 {
			return e
		}
		return socialNoticeTx(ctx, tx, []string{actor, recipient}, "library.changed", "")
	})
	return
}

func (db *Database) LibraryGrants(ctx context.Context, actor, issuedFor string) ([]LibraryGrant, error) {
	out := []LibraryGrant{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		q := grantSelect + ` AND g.recipient_id=$1`
		args := []any{actor}
		if issuedFor != "" {
			if _, err := personalArtifactTx(ctx, tx, actor, issuedFor, false); err != nil {
				return err
			}
			q = grantSelect + ` AND g.owner_id=$1 AND g.artifact_id=$2`
			args = append(args, issuedFor)
		}
		rows, err := tx.QueryContext(ctx, q+` ORDER BY g.created_at DESC,g.id`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			g, err := scanLibraryGrant(rows)
			if err != nil {
				return err
			}
			out = append(out, g)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) SharedLibraryContent(ctx context.Context, actor, grantID string) (g LibraryGrant, err error) {
	if _, e := uuid.Parse(grantID); e != nil {
		return g, ErrArtifactNotFound
	}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var e error
		g, e = scanLibraryGrant(tx.QueryRowContext(ctx, grantSelect+` AND g.recipient_id=$1 AND g.id=$2`, actor, grantID))
		return e
	})
	return
}

func (db *Database) RevokeLibraryGrant(ctx context.Context, actor, grantID string) error {
	if _, e := uuid.Parse(grantID); e != nil {
		return ErrArtifactNotFound
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var recipient string
		err := tx.QueryRowContext(ctx, `UPDATE personal_library_grants SET revoked_at=COALESCE(revoked_at,now()) WHERE owner_id=$1 AND id=$2 RETURNING recipient_id`, actor, grantID).Scan(&recipient)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrArtifactNotFound
		}
		if err != nil {
			return err
		}
		return socialNoticeTx(ctx, tx, []string{actor, recipient}, "library.changed", "")
	})
}

func (db *Database) LibraryRecipient(ctx context.Context, actor, name string) (string, error) {
	var user string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT id FROM users u WHERE lower(username)=lower($1) AND lifecycle_state='active' AND id<>$2
 AND NOT EXISTS (SELECT 1 FROM user_blocks WHERE (blocker_id,blocked_id) IN ((u.id,$2),($2,u.id)))`, name, actor).Scan(&user)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrArtifactNotFound
	}
	return user, err
}

func notifyLibraryRecipientsTx(ctx context.Context, tx *sql.Tx, actor, id string, includePinned bool) error {
	recipients, err := idsTx(ctx, tx, `SELECT DISTINCT recipient_id FROM personal_library_grants WHERE owner_id=$1 AND artifact_id=$2 AND revoked_at IS NULL AND ($3 OR pinned_version IS NULL)`, actor, id, includePinned)
	if err != nil {
		return err
	}
	for len(recipients) > 0 {
		n := min(len(recipients), 32)
		if err = socialNoticeTx(ctx, tx, recipients[:n], "library.changed", ""); err != nil {
			return err
		}
		recipients = recipients[n:]
	}
	return nil
}
