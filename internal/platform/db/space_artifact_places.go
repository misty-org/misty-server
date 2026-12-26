package db

import (
	"context"
	"database/sql"
	"math"

	"github.com/lib/pq"
)

const maxArtifactIcon = 64

func validArtifactPosition(position float64) bool {
	return !math.IsNaN(position) && !math.IsInf(position, 0)
}

// ArtifactPatch changes what is set. NotebookID "" takes a page out of its notebook.
type ArtifactPatch struct {
	Name       *string
	Path       *string
	Icon       *string
	Position   *float64
	NotebookID *string
	Shared     *bool
	Trashed    *bool
}

func (p ArtifactPatch) valid() bool {
	if p == (ArtifactPatch{}) {
		return false
	}
	if p.Trashed != nil && p != (ArtifactPatch{Trashed: p.Trashed}) {
		return false
	}
	return (p.Path == nil || validArtifactTag(*p.Path, maxArtifactPath)) && (p.Icon == nil || validArtifactTag(*p.Icon, maxArtifactIcon)) &&
		(p.Position == nil || validArtifactPosition(*p.Position))
}

func (db *Database) UpdateArtifact(ctx context.Context, userID, spaceID, artifactID string, patch ArtifactPatch) (*Artifact, error) {
	if !patch.valid() {
		return nil, ErrLibraryInvalid
	}
	var out Artifact
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if err := requireArtifactWriteTx(ctx, tx, userID, spaceID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, true)
		if err != nil {
			return err
		}
		if patch.Trashed != nil {
			out, err = trashArtifactTx(ctx, tx, userID, spaceID, artifact, *patch.Trashed)
			return err
		}
		if artifact.Trashed() {
			return ErrArtifactTrashed
		}
		out, err = patchArtifactTx(ctx, tx, userID, spaceID, artifact, patch)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func patchArtifactTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, artifact Artifact, patch ArtifactPatch) (Artifact, error) {
	next, err := placeArtifactTx(ctx, tx, userID, spaceID, artifact, patch)
	if err != nil {
		return Artifact{}, err
	}
	if patch.Name != nil {
		if next.Name, err = normalizeArtifactNameTx(ctx, tx, *patch.Name); err != nil {
			return Artifact{}, err
		}
	}
	if patch.Path != nil {
		next.Path = *patch.Path
	}
	if patch.Icon != nil {
		next.Icon = *patch.Icon
	}
	if patch.Position != nil {
		next.Position = *patch.Position
	}
	if next == artifact {
		return artifact, nil
	}
	// Moving something or changing who can see it is not an edit of it.
	edited := next.Name != artifact.Name || next.Path != artifact.Path || next.Icon != artifact.Icon
	if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET name=$2,path=$3,icon=$4,position=$5,notebook_id=NULLIF($6,''),shared=$7,
		updated_by=CASE WHEN $9 THEN $8 ELSE updated_by END,updated_at=CASE WHEN $9 THEN NOW() ELSE updated_at END WHERE id=$1`,
		artifact.ID, next.Name, next.Path, next.Icon, next.Position, next.NotebookID, next.Shared, userID, edited); err != nil {
		return Artifact{}, err
	}
	if artifact.Notebook && next.Shared != artifact.Shared {
		if err := notebookAccessTx(ctx, tx, userID, spaceID, artifact); err != nil {
			return Artifact{}, err
		}
	}
	saved, err := artifactTx(ctx, tx, userID, spaceID, artifact.ID, false)
	if err != nil {
		return Artifact{}, err
	}
	if saved.Open != artifact.Open {
		if err := signalArtifactAccessTx(ctx, tx, spaceID); err != nil {
			return Artifact{}, err
		}
		if !saved.Open {
			if err := recordArtifactHiddenTx(ctx, tx, spaceID, userID, saved); err != nil {
				return Artifact{}, err
			}
		}
	}
	return saved, recordArtifactChangedTx(ctx, tx, spaceID, userID, saved)
}

// placeArtifactTx works out the notebook and the switch of a page after a change. Only whoever made something can open it
// to the Space or close it, and moving it never opens it without saying so.
func placeArtifactTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, artifact Artifact, patch ArtifactPatch) (Artifact, error) {
	next := artifact
	if artifact.PageID != "" {
		// A file inside a page is where the page is, and as open.
		if patch.Shared != nil || patch.NotebookID != nil {
			return Artifact{}, ErrLibraryInvalid
		}
		return next, nil
	}
	if patch.Shared != nil {
		next.Shared = *patch.Shared
	}
	around := true
	if patch.NotebookID != nil && *patch.NotebookID != artifact.NotebookID {
		next.NotebookID = *patch.NotebookID
	}
	if next.NotebookID != "" {
		if next.Notebook {
			return Artifact{}, ErrLibraryInvalid
		}
		notebook, err := artifactNotebookTx(ctx, tx, userID, spaceID, next.NotebookID)
		if err != nil {
			return Artifact{}, err
		}
		around = notebook.Shared
	}
	if next.Shared && around && !artifact.Open && patch.Shared == nil {
		next.Shared = false
	}
	next.Open = next.Shared && around
	if artifact.CreatedBy != userID && (next.Shared != artifact.Shared || next.Open != artifact.Open) {
		return Artifact{}, ErrLibraryForbidden
	}
	return next, nil
}

// artifactNotebookTx is the notebook a page goes into, one the person can see.
func artifactNotebookTx(ctx context.Context, tx *sql.Tx, userID, spaceID, notebookID string) (Artifact, error) {
	notebook, err := artifactTx(ctx, tx, userID, spaceID, notebookID, true)
	if err != nil {
		return Artifact{}, err
	}
	if notebook.Trashed() {
		return Artifact{}, ErrArtifactTrashed
	}
	if !notebook.Notebook {
		return Artifact{}, ErrLibraryInvalid
	}
	return notebook, nil
}

// notebookAccessTx follows a notebook that was just shared or made private. Made private, it lets go of what others made
// in it: that goes back to their own Library, private.
func notebookAccessTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, before Artifact) error {
	inside, err := notebookPagesTx(ctx, tx, before.ID)
	if err != nil {
		return err
	}
	for _, page := range inside {
		if before.Shared && page.CreatedBy != before.CreatedBy {
			if err := releaseArtifactTx(ctx, tx, page); err != nil {
				return err
			}
		}
		if page.Shared && before.Shared {
			if err := recordArtifactHiddenTx(ctx, tx, spaceID, userID, page); err != nil {
				return err
			}
		}
		if err := recordPageChangedTx(ctx, tx, spaceID, userID, page.ID); err != nil {
			return err
		}
	}
	return nil
}

func notebookPagesTx(ctx context.Context, tx *sql.Tx, notebookID string) ([]Artifact, error) {
	return artifactsTx(ctx, tx, ` WHERE a.notebook_id=$1 ORDER BY a.id FOR UPDATE OF a`, notebookID)
}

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
	return artifactsTx(ctx, tx, ` WHERE a.page_id=ANY($1) ORDER BY a.id FOR UPDATE OF a`, pq.Array(ids))
}

// releaseArtifactTx puts a page back in its maker's own Library, private.
func releaseArtifactTx(ctx context.Context, tx *sql.Tx, page Artifact) error {
	_, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET notebook_id=NULL,shared=false WHERE id=$1`, page.ID)
	return err
}

// releasePrivatePagesTx keeps the private pages others have in a notebook out of what happens to it. Whoever put it in
// Trash doesn't know they are there.
func releasePrivatePagesTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, inside []Artifact) ([]Artifact, error) {
	rest := []Artifact{}
	for _, page := range inside {
		if page.Shared || page.CreatedBy == userID {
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
		if artifact.Notebook {
			inside, err := notebookPagesTx(ctx, tx, artifact.ID)
			if err != nil {
				return Artifact{}, err
			}
			if _, err := releasePrivatePagesTx(ctx, tx, userID, spaceID, inside); err != nil {
				return Artifact{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET trashed_at=NOW(),trashed_by=$2 WHERE id=$1`, artifact.ID, userID); err != nil {
			return Artifact{}, err
		}
	} else {
		// Its notebook may be in Trash by now. Then it comes back on its own, as open as it was.
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET trashed_at=NULL,trashed_by=NULL,
			notebook_id=CASE WHEN $2 THEN NULL ELSE notebook_id END,shared=CASE WHEN $2 THEN $3 ELSE shared END WHERE id=$1`,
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

// deleteArtifactTx deletes something for good, with the pages in it when it is a notebook and the files put inside them.
func deleteArtifactTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, artifact Artifact) ([]string, error) {
	gone := []Artifact{}
	if artifact.Notebook {
		inside, err := notebookPagesTx(ctx, tx, artifact.ID)
		if err != nil {
			return nil, err
		}
		if gone, err = releasePrivatePagesTx(ctx, tx, userID, spaceID, inside); err != nil {
			return nil, err
		}
	}
	files, err := pageFilesTx(ctx, tx, append(gone, artifact))
	if err != nil {
		return nil, err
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

// PurgeTrashedArtifacts deletes for good what has been in Trash for 30 days. The private pages of someone who left the
// Space go to Trash first, so they are there again if that person comes back in time.
func (db *Database) PurgeTrashedArtifacts(ctx context.Context, limit int) ([]string, int, error) {
	due := []struct{ id, spaceID string }{}
	err := db.serviceTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET trashed_at=NOW() WHERE id IN (
			SELECT a.id FROM space_artifacts a`+artifactAround+`
			WHERE a.page_id IS NULL AND a.trashed_at IS NULL AND NOT `+artifactOpen+`
			  AND NOT EXISTS(SELECT 1 FROM space_members m WHERE m.space_id=a.space_id AND m.user_id=a.created_by) LIMIT $1)`, limit); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id,space_id FROM space_artifacts WHERE trashed_at<NOW()-INTERVAL '30 days' ORDER BY trashed_at LIMIT $1`, limit)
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
			err := tx.QueryRowContext(ctx, `SELECT COALESCE(trashed_by,created_by) FROM space_artifacts
				WHERE id=$1 AND trashed_at<NOW()-INTERVAL '30 days' FOR UPDATE`, item.id).Scan(&trashedBy)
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
