package db

import (
	"context"
	"database/sql"
	"errors"
)

func (db *Database) CreateArtifact(ctx context.Context, in ArtifactCreateInput) (*ArtifactWrite, error) {
	if in.UploadID == "" {
		return nil, ErrLibraryInvalid
	}
	return db.createArtifact(ctx, in, func(tx *sql.Tx) (artifactBlob, int64, []string, error) {
		return resolveArtifactUploadTx(ctx, tx, in.UserID, in.SpaceID, in.UploadID)
	})
}

func (db *Database) CreateArtifactFromBlob(ctx context.Context, in ArtifactCreateInput, key, sha string, size int64) (*ArtifactWrite, error) {
	if !validArtifactContent(sha, size) {
		return nil, ErrLibraryInvalid
	}
	return db.createArtifact(ctx, in, func(tx *sql.Tx) (artifactBlob, int64, []string, error) {
		if err := artifactBlobReadyTx(ctx, tx, key); err != nil {
			return artifactBlob{}, 0, nil, err
		}
		if err := requireSpaceUploadSizeTx(ctx, tx, in.UserID, in.SpaceID, size); err != nil {
			return artifactBlob{}, 0, nil, err
		}
		if err := prepareStorageReservationTx(ctx, tx, in.UserID, in.SpaceID); err != nil {
			return artifactBlob{}, 0, nil, err
		}
		return artifactBlob{key: key, sha: sha, size: size}, 0, []string{}, nil
	})
}

func (db *Database) createArtifact(ctx context.Context, in ArtifactCreateInput, resolve func(*sql.Tx) (artifactBlob, int64, []string, error)) (*ArtifactWrite, error) {
	if !ValidArtifactID(in.ID) || !validArtifactTag(in.ThreadID, maxArtifactTagBytes) ||
		!validArtifactTag(in.Path, maxArtifactPath) {
		return nil, ErrLibraryInvalid
	}
	mime, err := normalizeArtifactMIME(in.MIME)
	if err != nil {
		return nil, err
	}
	out := &ArtifactWrite{DiscardKeys: []string{}, RetireKeys: []string{}}
	err = db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, in.UserID, in.SpaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "artifact:"+in.ID); err != nil {
			return err
		}
		var existingSpace string
		err := tx.QueryRowContext(ctx, `SELECT space_id FROM space_artifacts WHERE id=$1`, in.ID).Scan(&existingSpace)
		if err == nil {
			if existingSpace != in.SpaceID {
				return ErrArtifactIDTaken
			}
			out.Artifact, err = artifactTx(ctx, tx, in.SpaceID, in.ID, false)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		name, err := normalizeArtifactNameTx(ctx, tx, in.Name)
		if err != nil {
			return err
		}
		if err := requireArtifactAgentTx(ctx, tx, in.SpaceID, in.AgentID); err != nil {
			return err
		}
		if err := requireArtifactProjectTx(ctx, tx, in.SpaceID, in.ProjectID); err != nil {
			return err
		}
		blob, held, discard, err := resolve(tx)
		if err != nil {
			return err
		}
		out.DiscardKeys = discard
		if err := RequireStorageRoomTx(ctx, tx, in.UserID, in.SpaceID, blob.size-held); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_artifacts(id,space_id,name,mime,current_version,last_version,revision,
			agent_id,thread_id,project_id,path,created_by,updated_by)
			VALUES($1,$2,$3,$4,1,1,1,$5,$6,$7,$8,$9,$9)`,
			in.ID, in.SpaceID, name, mime, in.AgentID, in.ThreadID, in.ProjectID, in.Path, in.UserID); err != nil {
			return err
		}
		if err := insertArtifactVersionTx(ctx, tx, in.SpaceID, in.ID, 1, blob, in.UserID, in.AgentID, in.ThreadID); err != nil {
			return err
		}
		if out.Artifact, err = artifactTx(ctx, tx, in.SpaceID, in.ID, false); err != nil {
			return err
		}
		out.Created = true
		return recordArtifactChangedTx(ctx, tx, in.SpaceID, in.UserID, out.Artifact)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func saveArtifactVersionTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, artifact Artifact, blob artifactBlob, held int64, agentID, threadID string, current bool) (Artifact, int64, error) {
	if current && blob.sha == artifact.SHA256 && blob.size == artifact.Size {
		return artifact, artifact.CurrentVersion, nil
	}
	if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, blob.size-held); err != nil {
		return Artifact{}, 0, err
	}
	version := artifact.LastVersion + 1
	if err := insertArtifactVersionTx(ctx, tx, spaceID, artifact.ID, version, blob, userID, agentID, threadID); err != nil {
		return Artifact{}, 0, err
	}
	if current {
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET current_version=$2,last_version=$2,revision=revision+1,
			updated_by=$3,updated_at=NOW() WHERE id=$1`, artifact.ID, version, userID); err != nil {
			return Artifact{}, 0, err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET last_version=$2,updated_at=NOW() WHERE id=$1`, artifact.ID, version); err != nil {
		return Artifact{}, 0, err
	}
	saved, err := artifactTx(ctx, tx, spaceID, artifact.ID, false)
	if err != nil {
		return Artifact{}, 0, err
	}
	return saved, version, recordArtifactChangedTx(ctx, tx, spaceID, userID, saved)
}

func (db *Database) AddArtifactVersion(ctx context.Context, in ArtifactVersionInput) (*ArtifactWrite, error) {
	if in.UploadID == "" || !validArtifactTag(in.ThreadID, maxArtifactTagBytes) {
		return nil, ErrLibraryInvalid
	}
	out := &ArtifactWrite{DiscardKeys: []string{}, RetireKeys: []string{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, in.UserID, in.SpaceID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, in.SpaceID, in.ArtifactID, true)
		if err != nil {
			return err
		}
		if err := requireArtifactAgentTx(ctx, tx, in.SpaceID, in.AgentID); err != nil {
			return err
		}
		blob, held, discard, err := resolveArtifactUploadTx(ctx, tx, in.UserID, in.SpaceID, in.UploadID)
		if err != nil {
			return err
		}
		out.DiscardKeys = discard
		out.Artifact, _, err = saveArtifactVersionTx(ctx, tx, in.UserID, in.SpaceID, artifact, blob, held, in.AgentID, in.ThreadID, true)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) SaveArtifactBlob(ctx context.Context, userID, spaceID, artifactID, key, sha string, size, baseRevision int64, current bool) (*Artifact, int64, error) {
	if !validArtifactContent(sha, size) {
		return nil, 0, ErrLibraryInvalid
	}
	var out Artifact
	var version int64
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, spaceID, artifactID, true)
		if err != nil {
			return err
		}
		if current && artifact.Revision != baseRevision {
			return ArtifactStaleError{Revision: artifact.Revision}
		}
		if err := artifactBlobReadyTx(ctx, tx, key); err != nil {
			return err
		}
		if err := requireSpaceUploadSizeTx(ctx, tx, userID, spaceID, size); err != nil {
			return err
		}
		if err := prepareStorageReservationTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		out, version, err = saveArtifactVersionTx(ctx, tx, userID, spaceID, artifact, artifactBlob{key: key, sha: sha, size: size}, 0, "", "", current)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return &out, version, nil
}

func (db *Database) RenameArtifact(ctx context.Context, userID, spaceID, artifactID, rawName string) (*Artifact, error) {
	var out Artifact
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, spaceID, artifactID, true)
		if err != nil {
			return err
		}
		name, err := normalizeArtifactNameTx(ctx, tx, rawName)
		if err != nil {
			return err
		}
		if name == artifact.Name {
			out = artifact
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET name=$2,updated_by=$3,updated_at=NOW() WHERE id=$1`, artifactID, name, userID); err != nil {
			return err
		}
		if out, err = artifactTx(ctx, tx, spaceID, artifactID, false); err != nil {
			return err
		}
		return recordArtifactChangedTx(ctx, tx, spaceID, userID, out)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) RestoreArtifactVersion(ctx context.Context, userID, spaceID, artifactID string, version int64) (*Artifact, error) {
	var out Artifact
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, spaceID, artifactID, true)
		if err != nil {
			return err
		}
		if _, err := artifactVersionTx(ctx, tx, artifactID, version); err != nil {
			return err
		}
		if version == artifact.CurrentVersion {
			out = artifact
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET current_version=$2,revision=revision+1,updated_by=$3,updated_at=NOW() WHERE id=$1`,
			artifactID, version, userID); err != nil {
			return err
		}
		if out, err = artifactTx(ctx, tx, spaceID, artifactID, false); err != nil {
			return err
		}
		return recordArtifactChangedTx(ctx, tx, spaceID, userID, out)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) DeleteArtifactVersion(ctx context.Context, userID, spaceID, artifactID string, version int64) ([]string, error) {
	var retire []string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		artifact, err := artifactTx(ctx, tx, spaceID, artifactID, true)
		if err != nil {
			return err
		}
		if err := requireArtifactRemoveTx(ctx, tx, userID, spaceID, artifact); err != nil {
			return err
		}
		if _, err := artifactVersionTx(ctx, tx, artifactID, version); err != nil {
			return err
		}
		if version == artifact.CurrentVersion {
			return ErrArtifactCurrentVersion
		}
		if retire, err = dropArtifactVersionsTx(ctx, tx, spaceID, artifactID, `AND version=$2`, version); err != nil {
			return err
		}
		saved, err := artifactTx(ctx, tx, spaceID, artifactID, false)
		if err != nil {
			return err
		}
		return recordArtifactChangedTx(ctx, tx, spaceID, userID, saved)
	})
	return retire, err
}

func (db *Database) ClearArtifactVersions(ctx context.Context, userID, spaceID, artifactID string) (*ArtifactWrite, error) {
	out := &ArtifactWrite{DiscardKeys: []string{}, RetireKeys: []string{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		artifact, err := artifactTx(ctx, tx, spaceID, artifactID, true)
		if err != nil {
			return err
		}
		if err := requireArtifactRemoveTx(ctx, tx, userID, spaceID, artifact); err != nil {
			return err
		}
		if artifact.VersionCount <= 1 {
			out.Artifact = artifact
			return nil
		}
		if out.RetireKeys, err = dropArtifactVersionsTx(ctx, tx, spaceID, artifactID, `AND version<>$2`, artifact.CurrentVersion); err != nil {
			return err
		}
		if out.Artifact, err = artifactTx(ctx, tx, spaceID, artifactID, false); err != nil {
			return err
		}
		return recordArtifactChangedTx(ctx, tx, spaceID, userID, out.Artifact)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) DeleteArtifact(ctx context.Context, userID, spaceID, artifactID string) ([]string, error) {
	var retire []string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		artifact, err := artifactTx(ctx, tx, spaceID, artifactID, true)
		if err != nil {
			return err
		}
		if err := requireArtifactRemoveTx(ctx, tx, userID, spaceID, artifact); err != nil {
			return err
		}
		if retire, err = dropArtifactVersionsTx(ctx, tx, spaceID, artifactID, ``); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_artifacts WHERE id=$1`, artifactID); err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "artifact.deleted", artifactID, map[string]any{"id": artifactID}); err != nil {
			return err
		}
		return insertLibraryAuditTx(ctx, tx, spaceID, "", userID, "artifact.deleted", "artifact", artifactID, "success",
			map[string]any{"versions": artifact.VersionCount})
	})
	return retire, err
}
