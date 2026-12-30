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

func (db *Database) createArtifact(ctx context.Context, in ArtifactCreateInput, resolve func(*sql.Tx) (artifactBlob, int64, []string, error)) (*ArtifactWrite, error) {
	if !ValidArtifactID(in.ID) || !validArtifactTag(in.Path, maxArtifactPath) || !validArtifactTag(in.Icon, maxArtifactIcon) ||
		!validArtifactTag(in.ThreadID, 128) ||
		!validArtifactPosition(in.Position) || (in.Notebook && in.NotebookID != "") ||
		(in.PageID != "" && (in.Notebook || in.NotebookID != "" || in.ParentArtifactID != "" || in.Shared != nil)) {
		return nil, ErrLibraryInvalid
	}
	docType, err := normalizeArtifactDocType(in.DocType)
	if err != nil {
		return nil, err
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
			out.Artifact, err = artifactTx(ctx, tx, in.UserID, in.SpaceID, in.ID, false)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		name, err := normalizeArtifactNameTx(ctx, tx, in.Name)
		if err != nil {
			return err
		}
		shared := in.Shared != nil && *in.Shared
		if in.NotebookID != "" {
			if _, err := artifactNotebookTx(ctx, tx, in.UserID, in.SpaceID, in.NotebookID); err != nil {
				return err
			}
			shared = in.Shared == nil || *in.Shared
		}
		if in.ParentArtifactID != "" {
			parent, err := artifactParentTx(ctx, tx, in.UserID, in.SpaceID, in.ParentArtifactID)
			if err != nil {
				return err
			}
			if err := ensureNoArtifactParentCycleTx(ctx, tx, in.SpaceID, in.ID, in.ParentArtifactID); err != nil {
				return err
			}
			if in.Shared == nil {
				shared = parent.Open
			}
		}
		if in.TaskID != "" {
			var foundTask string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM space_tasks WHERE id=$1 AND space_id=$2`, in.TaskID, in.SpaceID).Scan(&foundTask); err != nil {
				return ErrLibraryInvalid
			}
		}
		if in.PageID != "" {
			page, err := artifactTx(ctx, tx, in.UserID, in.SpaceID, in.PageID, true)
			if err != nil {
				return err
			}
			if page.Trashed() {
				return ErrArtifactTrashed
			}
			if page.PageID != "" {
				return ErrLibraryInvalid
			}
		}
		blob, held, discard, err := resolve(tx)
		if err != nil {
			return err
		}
		out.DiscardKeys = discard
		if err := RequireStorageRoomTx(ctx, tx, in.UserID, in.SpaceID, blob.size-held); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO space_artifacts(id,space_id,name,mime,path,current_version,last_version,revision,
			created_by,updated_by,notebook,notebook_id,parent_artifact_id,doc_type,task_id,thread_id,shared,icon,position,page_id)
			VALUES($1,$2,$3,$4,$5,1,1,1,$6,$6,$7,NULLIF($8,''),NULLIF($9,''),$10,NULLIF($11,''),$12,$13,$14,CASE WHEN $15::float8=0 THEN date_part('epoch',clock_timestamp()) ELSE $15::float8 END,NULLIF($16,''))`,
			in.ID, in.SpaceID, name, mime, in.Path, in.UserID, in.Notebook, in.NotebookID, in.ParentArtifactID, docType, in.TaskID, in.ThreadID, shared, in.Icon, in.Position, in.PageID); err != nil {
			return err
		}
		if err := insertArtifactVersionTx(ctx, tx, in.SpaceID, in.ID, 1, blob, in.UserID, artifactVersionActor{
			Kind:           in.ActorKind,
			AgentLabel:     in.ActorAgentLabel,
			ConversationID: in.ActorConversationID,
		}); err != nil {
			return err
		}
		if out.Artifact, err = artifactTx(ctx, tx, in.UserID, in.SpaceID, in.ID, false); err != nil {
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

func saveArtifactVersionTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, artifact Artifact, version int64, blob artifactBlob, held int64, meta ...artifactVersionActor) (Artifact, error) {
	if blob.sha == artifact.SHA256 && blob.size == artifact.Size && version == artifact.CurrentVersion {
		return artifact, nil
	}
	if version != artifact.LastVersion+1 {
		return Artifact{}, ArtifactStaleError{Revision: artifact.LastVersion}
	}
	if err := RequireStorageRoomTx(ctx, tx, userID, spaceID, blob.size-held); err != nil {
		return Artifact{}, err
	}
	if err := insertArtifactVersionTx(ctx, tx, spaceID, artifact.ID, version, blob, userID, meta...); err != nil {
		return Artifact{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET current_version=$2,last_version=$2,revision=revision+1,
		updated_by=$3,updated_at=NOW() WHERE id=$1`, artifact.ID, version, userID); err != nil {
		return Artifact{}, err
	}
	saved, err := artifactTx(ctx, tx, userID, spaceID, artifact.ID, false)
	if err != nil {
		return Artifact{}, err
	}
	return saved, recordArtifactChangedTx(ctx, tx, spaceID, userID, saved)
}

func (db *Database) AddArtifactVersion(ctx context.Context, in ArtifactVersionInput) (*ArtifactWrite, error) {
	if in.UploadID == "" || in.Version < 2 {
		return nil, ErrLibraryInvalid
	}
	out := &ArtifactWrite{DiscardKeys: []string{}, RetireKeys: []string{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, in.UserID, in.SpaceID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, in.UserID, in.SpaceID, in.ArtifactID, true)
		if err != nil {
			return err
		}
		if artifact.Trashed() {
			return ErrArtifactTrashed
		}
		blob, held, discard, err := resolveArtifactUploadTx(ctx, tx, in.UserID, in.SpaceID, in.UploadID)
		if err != nil {
			return err
		}
		out.DiscardKeys = discard
		out.Artifact, err = saveArtifactVersionTx(ctx, tx, in.UserID, in.SpaceID, artifact, in.Version, blob, held, artifactVersionActor{
			Kind:           in.ActorKind,
			AgentLabel:     in.ActorAgentLabel,
			ConversationID: in.ActorConversationID,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) RestoreArtifactVersion(ctx context.Context, userID, spaceID, artifactID string, version int64) (*Artifact, error) {
	var out Artifact
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, true)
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
		if out, err = artifactTx(ctx, tx, userID, spaceID, artifactID, false); err != nil {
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
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, true)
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
		saved, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false)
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
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, true)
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
		if out.Artifact, err = artifactTx(ctx, tx, userID, spaceID, artifactID, false); err != nil {
			return err
		}
		return recordArtifactChangedTx(ctx, tx, spaceID, userID, out.Artifact)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
