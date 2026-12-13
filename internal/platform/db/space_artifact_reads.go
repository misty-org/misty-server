package db

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/lib/pq"
)

func (db *Database) Artifacts(ctx context.Context, userID, spaceID string, filter ArtifactFilter) (*ArtifactPage, error) {
	limit := filter.Limit
	if limit == 0 {
		limit = DefaultArtifactPage
	}
	if limit < 1 || limit > MaxArtifactPage {
		return nil, ErrLibraryInvalid
	}
	query := artifactSelect + ` WHERE a.space_id=$1 AND EXISTS(SELECT 1 FROM project_members pm
		JOIN space_members sm ON sm.space_id=pm.space_id AND sm.user_id=pm.user_id
		WHERE pm.project_id=a.project_id AND pm.user_id=$2)`
	args := []any{spaceID, userID}
	for _, tag := range []struct{ column, value string }{
		{"a.agent_id", filter.AgentID}, {"a.thread_id", filter.ThreadID}, {"a.project_id", filter.ProjectID},
	} {
		if tag.value == "" {
			continue
		}
		if !validArtifactTag(tag.value, maxArtifactTagBytes) {
			return nil, ErrLibraryInvalid
		}
		args = append(args, tag.value)
		query += fmt.Sprintf(` AND %s=$%d`, tag.column, len(args))
	}
	if filter.Cursor != "" {
		at, id, err := decodeArtifactCursor(filter.Cursor)
		if err != nil {
			return nil, err
		}
		args = append(args, at, id)
		query += fmt.Sprintf(` AND (a.updated_at,a.id)<($%d,$%d)`, len(args)-1, len(args))
	}
	args = append(args, limit+1)
	query += fmt.Sprintf(` ORDER BY a.updated_at DESC,a.id DESC LIMIT $%d`, len(args))
	page := &ArtifactPage{Artifacts: []Artifact{}}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			artifact, err := scanArtifact(rows)
			if err != nil {
				return err
			}
			page.Artifacts = append(page.Artifacts, artifact)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	if len(page.Artifacts) > limit {
		page.Artifacts = page.Artifacts[:limit]
		page.NextCursor = encodeArtifactCursor(page.Artifacts[limit-1])
	}
	return page, nil
}

func (db *Database) Artifact(ctx context.Context, userID, spaceID, artifactID string) (*Artifact, error) {
	var out Artifact
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var err error
		out, err = artifactTx(ctx, tx, userID, spaceID, artifactID, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) ArtifactVersions(ctx context.Context, userID, spaceID, artifactID string) ([]ArtifactVersion, error) {
	out := []ArtifactVersion{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, artifactVersionSelect+` WHERE artifact_id=$1 ORDER BY version DESC`, artifactID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			version, err := scanArtifactVersion(rows)
			if err != nil {
				return err
			}
			out = append(out, version)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) ArtifactContent(ctx context.Context, userID, spaceID, artifactID string, version int64) (*Artifact, *ArtifactVersion, error) {
	var artifact Artifact
	var content ArtifactVersion
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		var err error
		if artifact, err = artifactTx(ctx, tx, userID, spaceID, artifactID, false); err != nil {
			return err
		}
		if version == 0 {
			version = artifact.CurrentVersion
		}
		content, err = artifactVersionTx(ctx, tx, artifactID, version)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return &artifact, &content, nil
}

type MessageArtifact struct {
	ID             string `json:"id"`
	ProjectID      string `json:"project_id"`
	Name           string `json:"name"`
	MIME           string `json:"mime"`
	Size           int64  `json:"size"`
	CurrentVersion int64  `json:"current_version"`
}

func messageArtifactsTx(ctx context.Context, tx *sql.Tx, spaceID string, ids []string) ([]MessageArtifact, error) {
	out := []MessageArtifact{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.project_id,a.name,a.mime,v.byte_size,a.current_version
		FROM unnest($2::text[]) WITH ORDINALITY AS n(id,ord)
		JOIN space_artifacts a ON a.id=n.id AND a.space_id=$1
		JOIN space_artifact_versions v ON v.artifact_id=a.id AND v.version=a.current_version
		ORDER BY n.ord`, spaceID, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item MessageArtifact
		if err := rows.Scan(&item.ID, &item.ProjectID, &item.Name, &item.MIME, &item.Size, &item.CurrentVersion); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func requireMessageArtifactsTx(ctx context.Context, tx *sql.Tx, userID, spaceID string, ids []string) ([]MessageArtifact, error) {
	for _, id := range ids {
		if !ValidArtifactID(id) {
			return nil, ErrSpaceInvalid
		}
	}
	found, err := messageArtifactsTx(ctx, tx, spaceID, ids)
	if err != nil {
		return nil, err
	}
	if len(found) != len(ids) {
		return nil, ErrSpaceInvalid
	}
	for _, item := range found {
		sees, err := userSeesProjectTx(ctx, tx, spaceID, userID, item.ProjectID)
		if err != nil {
			return nil, err
		}
		if !sees {
			return nil, ErrSpaceInvalid
		}
	}
	return found, nil
}
