package api

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/misty-org/misty-server/internal/collab/file"
	"github.com/misty-org/misty-server/internal/platform/db"
)

func collabArtifactRefused(err error) bool {
	return errors.Is(err, db.ErrArtifactNotFound) || errors.Is(err, db.ErrLibraryNotFound) ||
		errors.Is(err, ErrLibraryObjectNotFound) || errors.Is(err, db.ErrSpaceNotFound) ||
		errors.Is(err, db.ErrSpaceForbidden) || errors.Is(err, db.ErrLibraryForbidden)
}

func collabArtifactError(err error) error {
	if err != nil && collabArtifactRefused(err) {
		return errors.Join(file.ErrRefused, err)
	}
	return err
}

func (s *SpaceArtifactService) CollabArtifacts() file.Content {
	return file.Content{Versions: s.collabVersions, SaveText: s.collabSaveText, KeepCopy: s.collabKeepCopy}
}

func (s *SpaceArtifactService) collabVersions(ctx context.Context, spaceID, artifactID, userID string) (file.Versions, error) {
	artifact, err := s.database.Artifact(ctx, userID, spaceID, artifactID)
	if err != nil {
		return file.Versions{}, collabArtifactError(err)
	}
	return file.Versions{Version: artifact.Revision, ContentVersion: artifact.Revision, ModifiedBy: artifact.UpdatedBy}, nil
}

func (s *SpaceArtifactService) collabSaveText(ctx context.Context, spaceID, artifactID, userID, text string, base int64) (int64, error) {
	if !utf8.ValidString(text) || len(text) > fileRoomTextBodyLimit {
		return 0, db.ErrSpaceInvalid
	}
	artifact, _, err := s.saveRoomText(ctx, userID, spaceID, artifactID, base, []byte(text), true)
	var stale db.ArtifactStaleError
	if errors.As(err, &stale) {
		return 0, &file.Stale{Version: stale.Revision}
	}
	if err != nil {
		return 0, collabArtifactError(err)
	}
	return artifact.Revision, nil
}

func (s *SpaceArtifactService) collabKeepCopy(ctx context.Context, spaceID, artifactID, userID, text string) (string, error) {
	if !utf8.ValidString(text) || len(text) > fileRoomTextBodyLimit {
		return "", db.ErrSpaceInvalid
	}
	artifact, version, err := s.saveRoomText(ctx, userID, spaceID, artifactID, 0, []byte(text), false)
	if err != nil {
		return "", collabArtifactError(err)
	}
	return fmt.Sprintf("%s (version %d)", artifact.Name, version), nil
}
