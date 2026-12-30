package db

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/lib/pq"
)

func artifactsTx(ctx context.Context, tx *sql.Tx, where string, args ...any) ([]Artifact, error) {
	rows, err := tx.QueryContext(ctx, artifactSelect+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Artifact{}
	for rows.Next() {
		page, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, page)
	}
	return out, rows.Err()
}

// pageFilesTx finds the files put inside pages.
func pageFilesTx(ctx context.Context, tx *sql.Tx, pages []Artifact) ([]Artifact, error) {
	ids := make([]string, len(pages))
	for i, page := range pages {
		ids[i] = page.ID
	}
	fileIDs, err := idsTx(ctx, tx, `SELECT id FROM space_artifacts WHERE page_id=ANY($1) ORDER BY id FOR UPDATE`, pq.Array(ids))
	if err != nil || len(fileIDs) == 0 {
		return []Artifact{}, err
	}
	return artifactsTx(ctx, tx, ` WHERE a.id=ANY($1) ORDER BY a.id`, pq.Array(fileIDs))
}

// releaseArtifactTx puts a page back in its maker's own Library, private.
func releaseArtifactTx(ctx context.Context, tx *sql.Tx, page Artifact) error {
	_, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET notebook_id=NULL,parent_artifact_id=NULL,shared=false WHERE id=$1`, page.ID)
	return err
}

// releasePrivatePagesTx keeps the private pages others have in a notebook or parent subtree out of what happens to it.
// Whoever puts it in Trash or deletes it doesn't know they are there.
func releasePrivatePagesTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, inside []Artifact) ([]Artifact, error) {
	rest := []Artifact{}
	for _, page := range inside {
		if page.Open || page.CreatedBy == userID {
			rest = append(rest, page)
			continue
		}
		if err := releaseArtifactTx(ctx, tx, page); err != nil {
			return nil, err
		}
		if err := recordPageChangedTx(ctx, tx, spaceID, userID, page.ID); err != nil {
			return nil, err
		}
	}
	return rest, nil
}

func trashArtifactTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, artifact Artifact, trashed bool) (Artifact, error) {
	if err := requireArtifactRemoveTx(ctx, tx, userID, spaceID, artifact); err != nil {
		return Artifact{}, err
	}
	if artifact.PageID != "" {
		return Artifact{}, ErrLibraryInvalid
	}
	if trashed == (artifact.TrashedAt != nil) {
		return artifact, nil
	}
	if trashed {
		descendants, err := artifactDescendantsTx(ctx, tx, artifact.ID)
		if err != nil {
			return Artifact{}, err
		}
		if len(descendants) > 0 {
			slices.SortFunc(descendants, func(a, b artifactDescendant) int {
				if c := cmp.Compare(a.depth, b.depth); c != 0 {
					return c
				}
				return cmp.Compare(a.artifact.ID, b.artifact.ID)
			})
			inside := make([]Artifact, len(descendants))
			for i, d := range descendants {
				inside[i] = d.artifact
			}
			if _, err := releasePrivatePagesTx(ctx, tx, userID, spaceID, inside); err != nil {
				return Artifact{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET trashed_at=NOW(),trashed_by=$2 WHERE id=$1`, artifact.ID, userID); err != nil {
			return Artifact{}, err
		}
	} else {
		// Its notebook or parent may be in Trash by now. Then it comes back on its own, as open as it was.
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET trashed_at=NULL,trashed_by=NULL,
			notebook_id=CASE WHEN $2 THEN NULL ELSE notebook_id END,
			parent_artifact_id=CASE WHEN $2 THEN NULL ELSE parent_artifact_id END,
			shared=CASE WHEN $2 THEN $3 ELSE shared END WHERE id=$1`,
			artifact.ID, artifact.NotebookTrashed, artifact.Open); err != nil {
			return Artifact{}, err
		}
	}
	if err := signalArtifactAccessTx(ctx, tx, spaceID); err != nil {
		return Artifact{}, err
	}
	saved, err := artifactTx(ctx, tx, userID, spaceID, artifact.ID, false)
	if err != nil {
		return Artifact{}, err
	}
	return saved, recordArtifactChangedTx(ctx, tx, spaceID, userID, saved)
}

func recordPageChangedTx(ctx context.Context, tx *sql.Tx, spaceID, userID, artifactID string) error {
	page, err := scanArtifact(tx.QueryRowContext(ctx, artifactSelect+` WHERE a.id=$1`, artifactID))
	if err != nil {
		return err
	}
	return recordArtifactChangedTx(ctx, tx, spaceID, userID, page)
}

// recordArtifactHiddenTx tells everyone but its maker to let go of something they can no longer see.
func recordArtifactHiddenTx(ctx context.Context, tx *sql.Tx, spaceID, userID string, artifact Artifact) error {
	_, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "artifact.hidden", artifact.ID,
		map[string]any{"id": artifact.ID, "owner_user_id": artifact.CreatedBy})
	return err
}

func signalArtifactAccessTx(ctx context.Context, tx *sql.Tx, spaceID string) error {
	return emitCollabSignalTx(ctx, tx, map[string]string{"kind": CollabSignalAccessChanged, "space_id": spaceID})
}

func (db *Database) DeleteArtifact(ctx context.Context, userID, spaceID, artifactID string) ([]string, error) {
	var retire []string
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, true)
		if err != nil {
			return err
		}
		if err := requireArtifactRemoveTx(ctx, tx, userID, spaceID, artifact); err != nil {
			return err
		}
		retire, err = deleteArtifactTx(ctx, tx, userID, spaceID, artifact)
		return err
	})
	return retire, err
}

// deleteArtifactTx deletes something for good, recursively handling notebook and parent_artifact_id descendants
// and the files put inside them while releasing other users' private descendants as private.
func deleteArtifactTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, artifact Artifact) ([]string, error) {
	descendants, err := artifactDescendantsTx(ctx, tx, artifact.ID)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(descendants, func(a, b artifactDescendant) int {
		if c := cmp.Compare(a.depth, b.depth); c != 0 {
			return c
		}
		return cmp.Compare(a.artifact.ID, b.artifact.ID)
	})
	inside := make([]Artifact, len(descendants))
	depths := make(map[string]int, len(descendants))
	for i, d := range descendants {
		inside[i] = d.artifact
		depths[d.artifact.ID] = d.depth
	}
	gone, err := releasePrivatePagesTx(ctx, tx, userID, spaceID, inside)
	if err != nil {
		return nil, err
	}
	// Delete deepest descendants first so parent_artifact_id (ON DELETE NO ACTION) is never violated.
	slices.SortFunc(gone, func(a, b Artifact) int {
		if c := cmp.Compare(depths[b.ID], depths[a.ID]); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	files, err := pageFilesTx(ctx, tx, append(append([]Artifact{}, gone...), artifact))
	if err != nil {
		return nil, err
	}
	// Clear parent_artifact_id and notebook_id on descendants being deleted in this transaction before deleting parents.
	if len(gone) > 0 {
		goneIDs := make([]string, len(gone))
		for i, item := range gone {
			goneIDs[i] = item.ID
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET parent_artifact_id=NULL,notebook_id=NULL WHERE id=ANY($1)`, pq.Array(goneIDs)); err != nil {
			return nil, err
		}
	}
	retire := []string{}
	for _, item := range append(append(files, gone...), artifact) {
		keys, err := dropArtifactVersionsTx(ctx, tx, spaceID, item.ID, ``)
		if err != nil {
			return nil, err
		}
		retire = append(retire, keys...)
		if err := purgeArtifactRoomTx(ctx, tx, spaceID, item.ID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM space_artifacts WHERE id=$1`, item.ID); err != nil {
			return nil, err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "artifact.deleted", item.ID, map[string]any{"id": item.ID}); err != nil {
			return nil, err
		}
		if err := insertLibraryAuditTx(ctx, tx, spaceID, "", userID, "artifact.deleted", "artifact", item.ID, "success",
			map[string]any{"versions": item.VersionCount}); err != nil {
			return nil, err
		}
	}
	return retire, nil
}

// purgeArtifactRoomTx deletes the live copy of a page and its history with it.
func purgeArtifactRoomTx(ctx context.Context, tx *sql.Tx, spaceID, artifactID string) error {
	rows, err := idsTx(ctx, tx, `UPDATE collab_rooms SET purged=true,updated_at=NOW() WHERE space_id=$1 AND room_key=$2 RETURNING id`,
		spaceID, "file:"+artifactID)
	if err != nil || len(rows) == 0 {
		return err
	}
	for _, statement := range []string{`DELETE FROM collab_documents WHERE room_id=ANY($1)`, `DELETE FROM collab_history WHERE room_id=ANY($1)`} {
		if _, err := tx.ExecContext(ctx, statement, pq.Array(rows)); err != nil {
			return err
		}
	}
	for _, roomID := range rows {
		if err := emitCollabSignalTx(ctx, tx, map[string]string{"kind": CollabSignalPurged, "room_id": roomID}); err != nil {
			return err
		}
	}
	return nil
}

// PurgeTrashedArtifacts deletes for good what has been in Trash past its Space's trash_retention_days.
// The private pages of someone who left the Space go to Trash first, so they are there again if that person comes back in time.
func (db *Database) PurgeTrashedArtifacts(ctx context.Context, limit int) ([]string, int, error) {
	due := []struct{ id, spaceID string }{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET trashed_at=NOW() WHERE id IN (
			SELECT a.id FROM space_artifacts a`+artifactAround+`
			WHERE a.page_id IS NULL AND a.trashed_at IS NULL AND NOT `+artifactOpen+`
			  AND NOT EXISTS(SELECT 1 FROM space_members m WHERE m.space_id=a.space_id AND m.user_id=a.created_by) LIMIT $1)`, limit); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT a.id,a.space_id FROM space_artifacts a
			JOIN spaces s ON s.id=a.space_id
			WHERE a.trashed_at IS NOT NULL AND a.trashed_at < NOW() - make_interval(days => COALESCE(s.trash_retention_days, 30))
			ORDER BY a.trashed_at LIMIT $1`, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item struct{ id, spaceID string }
			if err := rows.Scan(&item.id, &item.spaceID); err != nil {
				return err
			}
			due = append(due, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, 0, err
	}
	retire := []string{}
	for _, item := range due {
		if err := db.serviceTx(ctx, func(tx *sql.Tx) error {
			var trashedBy string
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(a.trashed_by,a.created_by) FROM space_artifacts a
				JOIN spaces s ON s.id=a.space_id
				WHERE a.id=$1 AND a.trashed_at < NOW() - make_interval(days => COALESCE(s.trash_retention_days, 30)) FOR UPDATE OF a`, item.id).Scan(&trashedBy)
			if err == sql.ErrNoRows {
				return nil
			}
			if err != nil {
				return err
			}
			artifact, err := scanArtifact(tx.QueryRowContext(ctx, artifactSelect+` WHERE a.id=$1`, item.id))
			if err != nil {
				return err
			}
			keys, err := deleteArtifactTx(ctx, tx, trashedBy, item.spaceID, artifact)
			retire = append(retire, keys...)
			return err
		}); err != nil {
			return retire, 0, err
		}
	}
	return retire, len(due), nil
}
