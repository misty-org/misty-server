package db

import (
	"cmp"
	"context"
	"database/sql"
	"math"
	"slices"

	"github.com/lib/pq"
)

const maxArtifactIcon = 64

func validArtifactPosition(position float64) bool {
	return !math.IsNaN(position) && !math.IsInf(position, 0)
}

// ArtifactPatch changes what is set. NotebookID "" takes a page out of its notebook.
// ParentArtifactID "" un-nests a document from its parent document.
type ArtifactPatch struct {
	Name             *string
	Path             *string
	Icon             *string
	Position         *float64
	NotebookID       *string
	ParentArtifactID *string
	DocType          *string
	TaskID           *string
	ThreadID         *string
	Shared           *bool
	Trashed          *bool
}

func (p ArtifactPatch) valid() bool {
	if p == (ArtifactPatch{}) {
		return false
	}
	if p.Trashed != nil && p != (ArtifactPatch{Trashed: p.Trashed}) {
		return false
	}
	return (p.Path == nil || validArtifactTag(*p.Path, maxArtifactPath)) && (p.Icon == nil || validArtifactTag(*p.Icon, maxArtifactIcon)) &&
		(p.ThreadID == nil || validArtifactTag(*p.ThreadID, 128)) &&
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
	if patch.DocType != nil {
		docType, err := normalizeArtifactDocType(*patch.DocType)
		if err != nil {
			return Artifact{}, err
		}
		next.DocType = docType
	}
	if patch.TaskID != nil {
		if *patch.TaskID != "" {
			var found string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM space_tasks WHERE id=$1 AND space_id=$2`, *patch.TaskID, spaceID).Scan(&found); err != nil {
				return Artifact{}, ErrLibraryInvalid
			}
		}
		next.TaskID = *patch.TaskID
	}
	if patch.ThreadID != nil {
		next.ThreadID = *patch.ThreadID
	}
	if next == artifact {
		return artifact, nil
	}
	var descendantsBefore []artifactDescendant
	if next.Open != artifact.Open || (artifact.Notebook && next.Shared != artifact.Shared) {
		descendantsBefore, err = artifactDescendantsTx(ctx, tx, artifact.ID)
		if err != nil {
			return Artifact{}, err
		}
	}
	// Moving something or changing who can see it is not an edit of it.
	edited := next.Name != artifact.Name || next.Path != artifact.Path || next.Icon != artifact.Icon || next.DocType != artifact.DocType
	if _, err := tx.ExecContext(ctx, `UPDATE space_artifacts SET name=$2,path=$3,icon=$4,position=$5,notebook_id=NULLIF($6,''),parent_artifact_id=NULLIF($7,''),doc_type=$8,task_id=NULLIF($9,''),thread_id=$10,shared=$11,
		updated_by=CASE WHEN $13 THEN $12 ELSE updated_by END,updated_at=CASE WHEN $13 THEN NOW() ELSE updated_at END WHERE id=$1`,
		artifact.ID, next.Name, next.Path, next.Icon, next.Position, next.NotebookID, next.ParentArtifactID, next.DocType, next.TaskID, next.ThreadID, next.Shared, userID, edited); err != nil {
		return Artifact{}, err
	}
	if len(descendantsBefore) > 0 {
		if err := descendantAccessTx(ctx, tx, userID, spaceID, artifact, next.Open, descendantsBefore); err != nil {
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
		if patch.Shared != nil || patch.NotebookID != nil || patch.ParentArtifactID != nil {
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
	if patch.ParentArtifactID != nil && *patch.ParentArtifactID != artifact.ParentArtifactID {
		next.ParentArtifactID = *patch.ParentArtifactID
	}
	if next.NotebookID != "" {
		if next.Notebook {
			return Artifact{}, ErrLibraryInvalid
		}
		notebook, err := artifactNotebookTx(ctx, tx, userID, spaceID, next.NotebookID)
		if err != nil {
			return Artifact{}, err
		}
		around = around && notebook.Open
	}
	if next.ParentArtifactID != "" {
		if next.ParentArtifactID == artifact.ID {
			return Artifact{}, ErrLibraryInvalid
		}
		parent, err := artifactParentTx(ctx, tx, userID, spaceID, next.ParentArtifactID)
		if err != nil {
			return Artifact{}, err
		}
		if err := ensureNoArtifactParentCycleTx(ctx, tx, spaceID, artifact.ID, next.ParentArtifactID); err != nil {
			return Artifact{}, err
		}
		around = around && parent.Open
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

// artifactParentTx validates a parent artifact that another document nests under.
func artifactParentTx(ctx context.Context, tx *sql.Tx, userID, spaceID, parentID string) (Artifact, error) {
	parent, err := artifactTx(ctx, tx, userID, spaceID, parentID, true)
	if err != nil {
		return Artifact{}, err
	}
	if parent.Trashed() {
		return Artifact{}, ErrArtifactTrashed
	}
	if parent.PageID != "" {
		return Artifact{}, ErrLibraryInvalid
	}
	return parent, nil
}

// ensureNoArtifactParentCycleTx prevents cycles and excessive nesting depth (> 32).
func ensureNoArtifactParentCycleTx(ctx context.Context, tx *sql.Tx, spaceID, artifactID, parentID string) error {
	var hit bool
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE anc AS (
		SELECT id, parent_artifact_id, notebook_id, 1 AS depth FROM space_artifacts WHERE id=$1 AND space_id=$2
		UNION ALL
		SELECT p.id, p.parent_artifact_id, p.notebook_id, a.depth + 1
		FROM anc a JOIN space_artifacts p ON p.id = COALESCE(a.parent_artifact_id, a.notebook_id)
		WHERE a.depth < 32
	) SELECT EXISTS(SELECT 1 FROM anc WHERE id=$3) OR EXISTS(SELECT 1 FROM anc WHERE depth>=32)`,
		parentID, spaceID, artifactID).Scan(&hit)
	if err != nil {
		return err
	}
	if hit {
		return ErrLibraryInvalid
	}
	return nil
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

type artifactDescendant struct {
	artifact Artifact
	depth    int
}

// artifactDescendantsTx locks and loads all nested descendants of rootID through notebook_id or parent_artifact_id.
func artifactDescendantsTx(ctx context.Context, tx *sql.Tx, rootID string) ([]artifactDescendant, error) {
	rows, err := tx.QueryContext(ctx, `WITH RECURSIVE tree AS (
		SELECT a.id, 1 AS depth
		FROM space_artifacts a
		WHERE a.page_id IS NULL AND (a.notebook_id=$1 OR a.parent_artifact_id=$1)
		UNION ALL
		SELECT c.id, t.depth + 1
		FROM tree t
		JOIN space_artifacts c ON c.page_id IS NULL AND (c.notebook_id=t.id OR c.parent_artifact_id=t.id)
		WHERE t.depth < 32
	),
	depths AS (
		SELECT id, max(depth) AS depth FROM tree GROUP BY id
	)
	SELECT d.id, d.depth
	FROM depths d
	JOIN space_artifacts a ON a.id = d.id
	ORDER BY a.id FOR UPDATE OF a`, rootID)
	if err != nil {
		return nil, err
	}
	depths := map[string]int{}
	ids := []string{}
	for rows.Next() {
		var id string
		var depth int
		if err := rows.Scan(&id, &depth); err != nil {
			rows.Close()
			return nil, err
		}
		depths[id] = depth
		ids = append(ids, id)
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	items, err := artifactsTx(ctx, tx, ` WHERE a.id=ANY($1) ORDER BY a.id`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	out := make([]artifactDescendant, 0, len(items))
	for _, item := range items {
		out = append(out, artifactDescendant{artifact: item, depth: depths[item.ID]})
	}
	return out, nil
}

// descendantAccessTx follows a notebook or parent document whose openness just changed. Made private, it lets go of what
// others made inside its subtree (back to their own Library, private), hides same-owner descendants, and emits artifact.hidden.
func descendantAccessTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, before Artifact, nextOpen bool, descendants []artifactDescendant) error {
	ordered := append([]artifactDescendant{}, descendants...)
	slices.SortFunc(ordered, func(a, b artifactDescendant) int {
		if c := cmp.Compare(a.depth, b.depth); c != 0 {
			return c
		}
		return cmp.Compare(a.artifact.ID, b.artifact.ID)
	})
	closing := before.Open && !nextOpen
	released := map[string]bool{}
	for _, entry := range ordered {
		page := entry.artifact
		if closing && (page.CreatedBy != before.CreatedBy || released[page.ParentArtifactID] || released[page.NotebookID]) {
			if err := releaseArtifactTx(ctx, tx, page); err != nil {
				return err
			}
			released[page.ID] = true
		}
		if closing && page.Open {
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
