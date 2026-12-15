package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

// Personal artifacts cannot be joined to Space uploads, search, rooms or thumbnails.
// The authenticated account is the only possible owner on this path.
const personalSelect = `SELECT a.id,'',a.name,a.mime,'',v.byte_size,a.current_version,a.current_version,
 a.current_version,'','',a.owner_id,a.owner_id,a.created_at,a.updated_at,a.current_version,v.sha256,v.blob_key
 FROM personal_artifacts a JOIN personal_artifact_versions v ON v.artifact_id=a.id AND v.version=a.current_version
 JOIN security_domains d ON d.kind='personal' AND d.owner_user_id=a.owner_id AND d.lifecycle_state='active'
 JOIN library_blobs b ON b.r2_object_key=v.blob_key AND b.security_domain_id=d.id AND b.lifecycle_state='ready'`

func personalDomainTx(ctx context.Context, tx *sql.Tx, actor string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM security_domains WHERE kind='personal' AND owner_user_id=$1 AND lifecycle_state='active' FOR SHARE`, actor).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrArtifactNotFound
	}
	return id, err
}

func personalArtifactTx(ctx context.Context, tx *sql.Tx, actor, id string, lock bool) (Artifact, error) {
	q := personalSelect + ` WHERE a.owner_id=$1 AND a.id=$2`
	if lock {
		q += " FOR UPDATE OF a"
	}
	a, err := scanArtifact(tx.QueryRowContext(ctx, q, actor, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, ErrArtifactNotFound
	}
	return a, err
}

func (db *Database) PersonalArtifacts(ctx context.Context, actor, query, cursor string) (ArtifactPage, error) {
	out := ArtifactPage{Artifacts: []Artifact{}}
	if len(query) > 255 {
		return out, ErrLibraryInvalid
	}
	q := personalSelect + ` WHERE a.owner_id=$1 AND strpos(lower(a.name),lower($2))>0`
	args := []any{actor, strings.TrimSpace(query), DefaultArtifactPage + 1}
	if cursor != "" {
		at, id, err := decodeArtifactCursor(cursor)
		if err != nil {
			return out, err
		}
		args = append(args, at, id)
		q += ` AND (a.updated_at,a.id)<($4,$5)`
	}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, q+` ORDER BY a.updated_at DESC,a.id DESC LIMIT $3`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			a, err := scanArtifact(rows)
			if err != nil {
				return err
			}
			if len(out.Artifacts) == DefaultArtifactPage {
				out.NextCursor = encodeArtifactCursor(out.Artifacts[DefaultArtifactPage-1])
				break
			}
			out.Artifacts = append(out.Artifacts, a)
		}
		return rows.Err()
	})
	return out, err
}

func personalVersionTx(ctx context.Context, tx *sql.Tx, a Artifact, version int64) (ArtifactVersion, error) {
	if version == 0 {
		version = a.CurrentVersion
	}
	v, err := scanArtifactVersion(tx.QueryRowContext(ctx, `SELECT v.version,v.byte_size,v.sha256,v.owner_id,'',v.created_at,v.blob_key
 FROM personal_artifact_versions v JOIN library_blobs b ON b.r2_object_key=v.blob_key AND b.lifecycle_state='ready'
 JOIN security_domains d ON d.id=b.security_domain_id AND d.kind='personal' AND d.owner_user_id=v.owner_id AND d.lifecycle_state='active'
 WHERE v.artifact_id=$1 AND v.owner_id=$2 AND v.version=$3 FOR SHARE OF v,b`, a.ID, a.CreatedBy, version))
	if errors.Is(err, sql.ErrNoRows) {
		return ArtifactVersion{}, ErrArtifactNotFound
	}
	return v, err
}

func (db *Database) PersonalArtifactContent(ctx context.Context, actor, id string, version int64) (a Artifact, v ArtifactVersion, err error) {
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var e error
		if a, e = personalArtifactTx(ctx, tx, actor, id, false); e != nil {
			return e
		}
		v, e = personalVersionTx(ctx, tx, a, version)
		return e
	})
	return
}

// Only a freshly staged, verified object can enter a domain. A copy never
// references the source domain's key, even when both owners are the same person.
func registerLibraryObjectTx(ctx context.Context, tx *sql.Tx, domain string, in artifactBlob) (artifactBlob, error) {
	if !validArtifactContent(in.sha, in.size) || !strings.HasPrefix(in.key, "library/") {
		return artifactBlob{}, ErrLibraryInvalid
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO library_blobs(id,security_domain_id,r2_object_key,sha256,byte_size,client_declared_mime_type,server_detected_mime_type,scan_status,processing_status,lifecycle_state)
 VALUES($1,$2,$3,$4,$5,$6,$6,'skipped','ready','ready')
 ON CONFLICT (security_domain_id,sha256,byte_size) WHERE lifecycle_state<>'deleted' DO NOTHING`, "blob_"+uuid.NewString(), domain, in.key, in.sha, in.size, ArtifactBlobMIME)
	if err != nil {
		return artifactBlob{}, err
	}
	in.key, err = artifactBlobKeyTx(ctx, tx, domain, in.sha, in.size)
	if err == nil && in.key == "" {
		err = ErrArtifactBlobMissing
	}
	return in, err
}

type PersonalArtifactInput struct {
	ID, Name, MIME, ObjectKey, SHA256 string
	Size, Version                     int64
}

func savePersonalTx(ctx context.Context, tx *sql.Tx, actor string, in PersonalArtifactInput) (Artifact, error) {
	if !ValidArtifactID(in.ID) || in.Version < 1 || !validArtifactContent(in.SHA256, in.Size) {
		return Artifact{}, ErrLibraryInvalid
	}
	domain, err := personalDomainTx(ctx, tx, actor)
	if err != nil {
		return Artifact{}, err
	}
	if err = lockAccountStorageTx(ctx, tx, actor); err != nil {
		return Artifact{}, err
	}
	name, err := normalizeArtifactNameTx(ctx, tx, in.Name)
	if err != nil {
		return Artifact{}, err
	}
	mime, err := normalizeArtifactMIME(in.MIME)
	if err != nil {
		return Artifact{}, err
	}
	old, err := personalArtifactTx(ctx, tx, actor, in.ID, true)
	switch {
	case errors.Is(err, ErrArtifactNotFound):
		if in.Version != 1 {
			return Artifact{}, ErrArtifactNotFound
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO personal_artifacts(id,owner_id,name,mime,current_version)
    VALUES($1,$2,$3,$4,1) ON CONFLICT DO NOTHING`, in.ID, actor, name, mime)
		if err != nil {
			return Artifact{}, err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return Artifact{}, ErrArtifactIDTaken
		}
	case err != nil:
		return Artifact{}, err
	default:
		if old.Name != name || old.MIME != mime {
			return Artifact{}, ErrLibraryConflict
		}
		if in.Version == old.CurrentVersion && old.SHA256 == in.SHA256 && old.Size == in.Size {
			return old, nil
		}
		if in.Version != old.CurrentVersion+1 {
			return Artifact{}, ArtifactStaleError{Revision: old.CurrentVersion}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE personal_artifacts SET current_version=$3,updated_at=now() WHERE owner_id=$1 AND id=$2`, actor, in.ID, in.Version); err != nil {
			return Artifact{}, err
		}
	}
	if err = RequireAccountStorageRoomTx(ctx, tx, actor, in.Size); err != nil {
		return Artifact{}, err
	}
	blob, err := registerLibraryObjectTx(ctx, tx, domain, artifactBlob{key: in.ObjectKey, sha: in.SHA256, size: in.Size})
	if err != nil {
		return Artifact{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO personal_artifact_versions(owner_id,artifact_id,version,byte_size,sha256,blob_key)
  VALUES($1,$2,$3,$4,$5,$6)`, actor, in.ID, in.Version, in.Size, in.SHA256, blob.key); err != nil {
		return Artifact{}, err
	}
	if in.Version > 1 {
		if err = notifyLibraryRecipientsTx(ctx, tx, actor, in.ID, false); err != nil {
			return Artifact{}, err
		}
	}
	return personalArtifactTx(ctx, tx, actor, in.ID, false)
}

func (db *Database) SavePersonalArtifact(ctx context.Context, actor string, in PersonalArtifactInput) (a Artifact, err error) {
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		var e error
		a, e = savePersonalTx(ctx, tx, actor, in)
		return e
	})
	return
}

func (db *Database) DeletePersonalArtifact(ctx context.Context, actor, id string, expected int64) ([]string, error) {
	var keys []string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		a, err := personalArtifactTx(ctx, tx, actor, id, true)
		if err != nil {
			return err
		}
		if a.CurrentVersion != expected {
			return ArtifactStaleError{Revision: a.CurrentVersion}
		}
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT blob_key FROM personal_artifact_versions WHERE owner_id=$1 AND artifact_id=$2`, actor, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				return err
			}
			keys = append(keys, key)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err = notifyLibraryRecipientsTx(ctx, tx, actor, id, true); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM personal_artifacts WHERE owner_id=$1 AND id=$2`, actor, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

func (db *Database) LibraryObjectRegistered(ctx context.Context, key string) (bool, error) {
	var registered bool
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM library_blobs WHERE r2_object_key=$1)`, key).Scan(&registered)
	})
	return registered, err
}
