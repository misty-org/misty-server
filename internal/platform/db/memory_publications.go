package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrMemoryConflict = errors.New("memory version conflict")
	ErrMemoryInvalid  = errors.New("invalid memory name or owner")
	ErrMemoryNotFound = errors.New("memory not found")
)

func init() {
	spaceWideEventFamilies = append(spaceWideEventFamilies, "space_memory.")
}

const (
	maxSpaceMemoryTitleLen = 256
	maxSpaceMemoryBodyLen  = 65536
	maxSpaceMemoryRefLen   = 256
)

type SpaceMemoryPublication struct {
	ID              string     `json:"id"`
	ServerID        string     `json:"server_id"`
	SpaceID         string     `json:"space_id"`
	PublishedBy     string     `json:"published_by"`
	PublishedByName string     `json:"published_by_name,omitempty"`
	Title           string     `json:"title"`
	Body            string     `json:"body"`
	SourceRef       string     `json:"source_ref"`
	Revision        int64      `json:"revision"`
	SupersededBy    *string    `json:"superseded_by,omitempty"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	WithdrawnAt     *time.Time `json:"withdrawn_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type CreateSpaceMemoryPublicationInput struct {
	ID        string
	SpaceID   string
	Title     string
	Body      string
	SourceRef string
	ExpiresAt *time.Time
}

type UpdateSpaceMemoryPublicationInput struct {
	Title            *string
	Body             *string
	SourceRef        *string
	ExpiresAt        *time.Time
	ClearExpiresAt   bool
	Supersede        bool
	ExpectedRevision int64
}

type ListSpaceMemoryPublicationsFilter struct {
	Query             string
	IncludeWithdrawn  bool
	IncludeSuperseded bool
	IncludeExpired    bool
	Limit             int
}

func scanSpaceMemoryPublication(scanner interface{ Scan(...any) error }) (*SpaceMemoryPublication, error) {
	var (
		p            SpaceMemoryPublication
		pubName      sql.NullString
		supersededBy sql.NullString
		expiresAt    sql.NullTime
		withdrawnAt  sql.NullTime
	)
	if err := scanner.Scan(
		&p.ID, &p.ServerID, &p.SpaceID, &p.PublishedBy, &pubName,
		&p.Title, &p.Body, &p.SourceRef, &p.Revision,
		&supersededBy, &expiresAt, &withdrawnAt, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if pubName.Valid {
		p.PublishedByName = pubName.String
	}
	if supersededBy.Valid && supersededBy.String != "" {
		s := supersededBy.String
		p.SupersededBy = &s
	}
	if expiresAt.Valid {
		t := expiresAt.Time.UTC()
		p.ExpiresAt = &t
	}
	if withdrawnAt.Valid {
		t := withdrawnAt.Time.UTC()
		p.WithdrawnAt = &t
	}
	return &p, nil
}

func escapeILIKEPattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func (db *Database) ListSpaceMemoryPublications(ctx context.Context, userID, spaceID string, filter ListSpaceMemoryPublicationsFilter) ([]SpaceMemoryPublication, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		return nil, ErrMemoryInvalid
	}
	limit := filter.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	query := strings.TrimSpace(filter.Query)
	pattern := ""
	if query != "" {
		pattern = escapeILIKEPattern(query)
	}

	out := []SpaceMemoryPublication{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT p.id, p.server_id, p.space_id, p.published_by, COALESCE(u.username, ''),
			       p.title, p.body, p.source_ref, p.revision,
			       p.superseded_by, p.expires_at, p.withdrawn_at, p.created_at, p.updated_at
			FROM space_memory_publications p
			LEFT JOIN users u ON u.id = p.published_by
			WHERE p.space_id = $1
			  AND p.server_id = $2
			  AND ($3 OR p.withdrawn_at IS NULL)
			  AND ($4 OR p.superseded_by IS NULL)
			  AND ($5 OR p.expires_at IS NULL OR p.expires_at > now())
			  AND ($6 = '' OR p.title ILIKE $6 ESCAPE '\' OR p.body ILIKE $6 ESCAPE '\')
			ORDER BY p.updated_at DESC, p.id ASC
			LIMIT $7
		`, spaceID, serverID, filter.IncludeWithdrawn, filter.IncludeSuperseded, filter.IncludeExpired, pattern, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			pub, err := scanSpaceMemoryPublication(rows)
			if err != nil {
				return err
			}
			out = append(out, *pub)
		}
		return rows.Err()
	})
	return out, err
}

func (db *Database) PublishSpaceMemory(ctx context.Context, userID string, in CreateSpaceMemoryPublicationInput) (*SpaceMemoryPublication, error) {
	spaceID := strings.TrimSpace(in.SpaceID)
	title := strings.TrimSpace(in.Title)
	body := strings.TrimSpace(in.Body)
	sourceRef := strings.TrimSpace(in.SourceRef)
	id := strings.TrimSpace(in.ID)
	if spaceID == "" || title == "" || len(title) > maxSpaceMemoryTitleLen ||
		body == "" || len(body) > maxSpaceMemoryBodyLen ||
		len(sourceRef) > maxSpaceMemoryRefLen || len(id) > 128 {
		return nil, ErrMemoryInvalid
	}
	if id == "" {
		id = "spub_" + uuid.NewString()
	}

	var out *SpaceMemoryPublication
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		var expiresArg any
		if in.ExpiresAt != nil {
			expiresArg = in.ExpiresAt.UTC()
		}
		row := tx.QueryRowContext(ctx, `
			INSERT INTO space_memory_publications (
				id, server_id, space_id, published_by, title, body, source_ref, revision, expires_at
			)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 1, $8)
			ON CONFLICT (id) DO NOTHING
			RETURNING id, server_id, space_id, published_by,
			          COALESCE((SELECT username FROM users WHERE id = published_by), ''),
			          title, body, source_ref, revision,
			          superseded_by, expires_at, withdrawn_at, created_at, updated_at
		`, id, serverID, spaceID, userID, title, body, sourceRef, expiresArg)
		pub, err := scanSpaceMemoryPublication(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMemoryConflict
		}
		if err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space_memory.updated", pub.ID, map[string]any{
			"publication_id": pub.ID,
			"space_id":       spaceID,
			"action":         "published",
			"revision":       pub.Revision,
		}); err != nil {
			return err
		}
		out = pub
		return nil
	})
	return out, err
}

func (db *Database) UpdateSpaceMemoryPublication(ctx context.Context, userID, spaceID, pubID string, in UpdateSpaceMemoryPublicationInput) (*SpaceMemoryPublication, error) {
	spaceID = strings.TrimSpace(spaceID)
	pubID = strings.TrimSpace(pubID)
	if spaceID == "" || pubID == "" || in.ExpectedRevision < 0 {
		return nil, ErrMemoryInvalid
	}

	var out *SpaceMemoryPublication
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		cur, err := scanSpaceMemoryPublication(tx.QueryRowContext(ctx, `
			SELECT p.id, p.server_id, p.space_id, p.published_by, COALESCE(u.username, ''),
			       p.title, p.body, p.source_ref, p.revision,
			       p.superseded_by, p.expires_at, p.withdrawn_at, p.created_at, p.updated_at
			FROM space_memory_publications p
			LEFT JOIN users u ON u.id = p.published_by
			WHERE p.id = $1 AND p.space_id = $2 AND p.server_id = $3
			  AND p.withdrawn_at IS NULL AND p.superseded_by IS NULL
		`, pubID, spaceID, serverID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMemoryNotFound
		}
		if err != nil {
			return err
		}
		if in.ExpectedRevision > 0 && cur.Revision != in.ExpectedRevision {
			return ErrMemoryConflict
		}

		nextTitle := cur.Title
		if in.Title != nil {
			nextTitle = strings.TrimSpace(*in.Title)
		}
		nextBody := cur.Body
		if in.Body != nil {
			nextBody = strings.TrimSpace(*in.Body)
		}
		nextSourceRef := cur.SourceRef
		if in.SourceRef != nil {
			nextSourceRef = strings.TrimSpace(*in.SourceRef)
		}
		if nextTitle == "" || len(nextTitle) > maxSpaceMemoryTitleLen ||
			nextBody == "" || len(nextBody) > maxSpaceMemoryBodyLen ||
			len(nextSourceRef) > maxSpaceMemoryRefLen {
			return ErrMemoryInvalid
		}

		var nextExpires any
		if cur.ExpiresAt != nil {
			nextExpires = cur.ExpiresAt.UTC()
		}
		if in.ClearExpiresAt {
			nextExpires = nil
		} else if in.ExpiresAt != nil {
			nextExpires = in.ExpiresAt.UTC()
		}

		shouldSupersede := in.Supersede || in.Title != nil || in.Body != nil
		if shouldSupersede {
			newID := "spub_" + uuid.NewString()
			row := tx.QueryRowContext(ctx, `
				INSERT INTO space_memory_publications (
					id, server_id, space_id, published_by, title, body, source_ref, revision, expires_at
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
				RETURNING id, server_id, space_id, published_by,
				          COALESCE((SELECT username FROM users WHERE id = published_by), ''),
				          title, body, source_ref, revision,
				          superseded_by, expires_at, withdrawn_at, created_at, updated_at
			`, newID, serverID, spaceID, userID, nextTitle, nextBody, nextSourceRef, cur.Revision+1, nextExpires)
			createdPub, err := scanSpaceMemoryPublication(row)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx, `
				UPDATE space_memory_publications
				SET superseded_by = $4, updated_at = now()
				WHERE id = $1 AND space_id = $2 AND server_id = $3 AND superseded_by IS NULL AND withdrawn_at IS NULL
			`, cur.ID, spaceID, serverID, createdPub.ID)
			if err != nil {
				return err
			}
			if affected, _ := res.RowsAffected(); affected == 0 {
				return ErrMemoryConflict
			}
			if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space_memory.updated", createdPub.ID, map[string]any{
				"publication_id": createdPub.ID,
				"superseded_id":  cur.ID,
				"space_id":       spaceID,
				"action":         "superseded",
				"revision":       createdPub.Revision,
			}); err != nil {
				return err
			}
			out = createdPub
			return nil
		}

		row := tx.QueryRowContext(ctx, `
			UPDATE space_memory_publications
			SET source_ref = $4, expires_at = $5, revision = revision + 1, updated_at = now()
			WHERE id = $1 AND space_id = $2 AND server_id = $3 AND revision = $6
			  AND superseded_by IS NULL AND withdrawn_at IS NULL
			RETURNING id, server_id, space_id, published_by,
			          COALESCE((SELECT username FROM users WHERE id = published_by), ''),
			          title, body, source_ref, revision,
			          superseded_by, expires_at, withdrawn_at, created_at, updated_at
		`, cur.ID, spaceID, serverID, nextSourceRef, nextExpires, cur.Revision)
		updated, err := scanSpaceMemoryPublication(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMemoryConflict
		}
		if err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space_memory.updated", updated.ID, map[string]any{
			"publication_id": updated.ID,
			"space_id":       spaceID,
			"action":         "updated",
			"revision":       updated.Revision,
		}); err != nil {
			return err
		}
		out = updated
		return nil
	})
	return out, err
}

func (db *Database) WithdrawSpaceMemoryPublication(ctx context.Context, userID, spaceID, pubID string) (*SpaceMemoryPublication, error) {
	spaceID = strings.TrimSpace(spaceID)
	pubID = strings.TrimSpace(pubID)
	if spaceID == "" || pubID == "" {
		return nil, ErrMemoryInvalid
	}
	var out *SpaceMemoryPublication
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := memberAccessTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		serverID, err := getOrInitServerIDTx(ctx, tx)
		if err != nil {
			return err
		}
		row := tx.QueryRowContext(ctx, `
			UPDATE space_memory_publications
			SET withdrawn_at = now(), revision = revision + 1, updated_at = now()
			WHERE id = $1 AND space_id = $2 AND server_id = $3 AND withdrawn_at IS NULL
			RETURNING id, server_id, space_id, published_by,
			          COALESCE((SELECT username FROM users WHERE id = published_by), ''),
			          title, body, source_ref, revision,
			          superseded_by, expires_at, withdrawn_at, created_at, updated_at
		`, pubID, spaceID, serverID)
		pub, err := scanSpaceMemoryPublication(row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMemoryNotFound
		}
		if err != nil {
			return err
		}
		if _, err := recordSpaceEventTx(ctx, tx, spaceID, userID, "space_memory.withdrawn", pub.ID, map[string]any{
			"publication_id": pub.ID,
			"space_id":       spaceID,
			"action":         "withdrawn",
			"revision":       pub.Revision,
		}); err != nil {
			return err
		}
		out = pub
		return nil
	})
	return out, err
}
