package db

import (
	"cmp"
	"context"
	"database/sql"
	"strings"
	"time"
)

type MemoryFileSearchHit struct {
	ID             string     `json:"id"`
	SpaceID        *string    `json:"space_id,omitempty"`
	OwnerUserID    string     `json:"owner_user_id"`
	OwnerName      string     `json:"owner_name,omitempty"`
	Path           string     `json:"path"`
	Snippet        string     `json:"snippet"`
	IsPublic       bool       `json:"is_public"`
	Version        int64      `json:"version"`
	Origin         string     `json:"origin"`
	CheckedVersion int64      `json:"checked_version"`
	CheckedAt      *time.Time `json:"checked_at,omitempty"`
	IsChecked      bool       `json:"is_checked"`
	Rank           float64    `json:"rank"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

func (db *Database) SearchMemoryFiles(
	ctx context.Context,
	userID, query, spaceID string,
	includeTeammates bool,
	limit int,
) ([]MemoryFileSearchHit, error) {
	query = strings.TrimSpace(query)
	spaceID = strings.TrimSpace(spaceID)
	if query == "" || len(query) > 512 {
		return nil, ErrMemoryInvalid
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	out, ids := []MemoryFileSearchHit{}, []string{}
	err := db.WithRLSContext(ctx, ServiceRLSSettings(), func(tx *sql.Tx) error {
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		if spaceID != "" {
			if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
				return err
			}
		}
		rows, err := tx.QueryContext(ctx, `
			WITH q AS (SELECT plainto_tsquery('english', $2) AS tsq)
			SELECT mf.id, mf.space_id, mf.owner_user_id, COALESCE(u.username,''), mf.path,
			       ts_headline('english', mf.content, q.tsq, 'MaxWords=35, MinWords=15, MaxFragments=2') AS snippet,
			       mf.is_public, mf.version, mf.origin, mf.checked_version, mf.checked_at,
			       ts_rank(mf.search_tsv, q.tsq)::double precision AS rank,
			       mf.updated_at
			FROM memory_files mf
			JOIN users u ON u.id = mf.owner_user_id
			CROSS JOIN q
			WHERE mf.server_id = $1
			  AND mf.trashed_at IS NULL
			  AND q.tsq <> ''::tsquery
			  AND mf.search_tsv @@ q.tsq
			  AND ($3 = '' OR mf.space_id = $3)
			  AND (
			      mf.owner_user_id = $4
			      OR (
			          $5
			          AND mf.owner_user_id <> $4
			          AND mf.is_public = true
			          AND mf.departed_at IS NULL
			          AND mf.space_id IS NOT NULL
			          AND EXISTS (
			              SELECT 1 FROM space_members sm
			              JOIN spaces s ON s.id = sm.space_id
			              WHERE sm.space_id = mf.space_id
			                AND sm.user_id = $4
			                AND s.lifecycle_state = 'active'
			          )
			      )
			  )
			ORDER BY rank DESC, mf.updated_at DESC, mf.id ASC
			LIMIT $6
		`, serverID, query, spaceID, userID, includeTeammates, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				hit       MemoryFileSearchHit
				sID       sql.NullString
				checkedAt sql.NullTime
			)
			if err := rows.Scan(
				&hit.ID, &sID, &hit.OwnerUserID, &hit.OwnerName, &hit.Path,
				&hit.Snippet, &hit.IsPublic, &hit.Version, &hit.Origin,
				&hit.CheckedVersion, &checkedAt, &hit.Rank, &hit.UpdatedAt,
			); err != nil {
				return err
			}
			if sID.Valid && sID.String != "" {
				s := sID.String
				hit.SpaceID = &s
			}
			if checkedAt.Valid {
				t := checkedAt.Time.UTC()
				hit.CheckedAt = &t
			}
			hit.IsChecked = hit.CheckedVersion > 0 && hit.CheckedVersion == hit.Version && hit.CheckedAt != nil
			out = append(out, hit)
			ids = append(ids, hit.ID)
		}
		if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
			return err
		}
		return noteRunMemoryTx(ctx, tx, ids)
	})
	return out, err
}
