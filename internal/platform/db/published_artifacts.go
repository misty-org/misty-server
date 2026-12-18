package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxActivePublicationsPerArtifact = 20

var (
	ErrPublishedArtifactNotFound = errors.New("published artifact not found")
	ErrArtifactNotPublishable    = errors.New("only html and markdown artifacts can be published")
	ErrPublishedArtifactLimit    = errors.New("artifact has too many active publications")
	publicationSlugPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}$`)
)

type PublishedArtifact struct {
	Slug        string     `json:"slug"`
	SpaceID     string     `json:"space_id"`
	ArtifactID  string     `json:"artifact_id"`
	Version     int64      `json:"version"`
	Title       string     `json:"title"`
	MIME        string     `json:"mime"`
	PublishedBy string     `json:"published_by"`
	CreatedAt   time.Time  `json:"created_at"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`
}

type PublicArtifactBlob struct {
	Publication PublishedArtifact
	BlobKey     string
	ByteSize    int64
	SHA256      string
}

func ValidPublicationSlug(slug string) bool {
	return publicationSlugPattern.MatchString(slug)
}

func PublishableArtifactMIME(rawMIME, name string) (string, bool) {
	mime := strings.ToLower(strings.TrimSpace(strings.Split(rawMIME, ";")[0]))
	lowerName := strings.ToLower(strings.TrimSpace(name))
	generic := mime == "" || mime == "text/plain" || mime == "application/octet-stream"
	if mime == "text/html" || (generic && (strings.HasSuffix(lowerName, ".html") || strings.HasSuffix(lowerName, ".htm"))) {
		return "text/html", true
	}
	if mime == "text/markdown" || mime == "text/x-markdown" || (generic && (strings.HasSuffix(lowerName, ".md") || strings.HasSuffix(lowerName, ".markdown"))) {
		return "text/markdown", true
	}
	return "", false
}

func generatePublicationSlug() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func (db *Database) CreatePublishedArtifact(
	ctx context.Context,
	userID, spaceID, artifactID string,
	version int64,
	title string,
) (*PublishedArtifact, error) {
	var out PublishedArtifact
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false)
		if err != nil {
			return err
		}
		if err := requireArtifactRemoveTx(ctx, tx, userID, spaceID, artifact); err != nil {
			return err
		}
		pubMIME, ok := PublishableArtifactMIME(artifact.MIME, artifact.Name)
		if !ok {
			return ErrArtifactNotPublishable
		}
		targetVersion := version
		if targetVersion == 0 {
			targetVersion = artifact.CurrentVersion
		}
		if targetVersion < 1 {
			return ErrLibraryInvalid
		}
		if _, err := artifactVersionTx(ctx, tx, artifactID, targetVersion); err != nil {
			return err
		}
		var activeCount int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM published_artifacts WHERE space_id=$1 AND artifact_id=$2 AND revoked_at IS NULL`,
			spaceID, artifactID).Scan(&activeCount); err != nil {
			return err
		}
		if activeCount >= MaxActivePublicationsPerArtifact {
			return ErrPublishedArtifactLimit
		}
		trimmedTitle := strings.TrimSpace(title)
		if trimmedTitle == "" {
			trimmedTitle = artifact.Name
		}
		if len(trimmedTitle) == 0 || len(trimmedTitle) > 255 || !utf8.ValidString(trimmedTitle) || hasControlChars(trimmedTitle) {
			return ErrLibraryInvalid
		}
		slug, err := generatePublicationSlug()
		if err != nil {
			return err
		}
		out = PublishedArtifact{
			Slug:        slug,
			SpaceID:     spaceID,
			ArtifactID:  artifactID,
			Version:     targetVersion,
			Title:       trimmedTitle,
			MIME:        pubMIME,
			PublishedBy: userID,
		}
		return tx.QueryRowContext(ctx,
			`INSERT INTO published_artifacts(slug,space_id,artifact_id,version,title,mime,published_by)
			 VALUES($1,$2,$3,$4,$5,$6,$7)
			 RETURNING created_at`,
			out.Slug, out.SpaceID, out.ArtifactID, out.Version, out.Title, out.MIME, out.PublishedBy,
		).Scan(&out.CreatedAt)
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (db *Database) ListPublishedArtifacts(ctx context.Context, userID, spaceID, artifactID string) ([]PublishedArtifact, error) {
	out := []PublishedArtifact{}
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		if _, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT slug,space_id,artifact_id,version,title,mime,published_by,created_at
			 FROM published_artifacts
			 WHERE space_id=$1 AND artifact_id=$2 AND revoked_at IS NULL
			 ORDER BY created_at DESC, slug DESC`,
			spaceID, artifactID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item PublishedArtifact
			if err := rows.Scan(
				&item.Slug, &item.SpaceID, &item.ArtifactID, &item.Version,
				&item.Title, &item.MIME, &item.PublishedBy, &item.CreatedAt,
			); err != nil {
				return err
			}
			out = append(out, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (db *Database) RevokePublishedArtifact(ctx context.Context, userID, spaceID, artifactID, slug string) error {
	if !ValidPublicationSlug(slug) {
		return ErrPublishedArtifactNotFound
	}
	return db.SpaceTx(ctx, func(tx *sql.Tx) error {
		if _, err := requireSpaceMemberTx(ctx, tx, spaceID, userID); err != nil {
			return err
		}
		artifact, err := artifactTx(ctx, tx, userID, spaceID, artifactID, false)
		if err != nil {
			return err
		}
		if err := requireArtifactRemoveTx(ctx, tx, userID, spaceID, artifact); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE published_artifacts SET revoked_at=now()
			 WHERE slug=$1 AND space_id=$2 AND artifact_id=$3 AND revoked_at IS NULL`,
			slug, spaceID, artifactID)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrPublishedArtifactNotFound
		}
		return nil
	})
}

func (db *Database) PublicArtifactBySlug(ctx context.Context, slug string) (*PublicArtifactBlob, error) {
	if !ValidPublicationSlug(slug) {
		return nil, ErrPublishedArtifactNotFound
	}
	var out PublicArtifactBlob
	err := db.SpaceTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx,
			`SELECT p.slug,p.space_id,p.artifact_id,p.version,p.title,p.mime,p.published_by,p.created_at,
			        v.blob_key,v.byte_size,v.sha256
			 FROM published_artifacts p
			 JOIN space_artifact_versions v ON v.artifact_id=p.artifact_id AND v.version=p.version
			 WHERE p.slug=$1 AND p.revoked_at IS NULL`,
			slug).Scan(
			&out.Publication.Slug, &out.Publication.SpaceID, &out.Publication.ArtifactID,
			&out.Publication.Version, &out.Publication.Title, &out.Publication.MIME,
			&out.Publication.PublishedBy, &out.Publication.CreatedAt,
			&out.BlobKey, &out.ByteSize, &out.SHA256,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPublishedArtifactNotFound
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}
