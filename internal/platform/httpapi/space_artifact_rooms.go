package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strings"

	"github.com/misty-org/misty-server/internal/platform/db"
)

const fileRoomTextBodyLimit = 9 << 20

var plainTextExtensions = map[string]bool{
	".txt": true, ".text": true, ".md": true, ".markdown": true, ".mdx": true, ".rst": true, ".adoc": true,
	".csv": true, ".tsv": true, ".log": true, ".ini": true, ".cfg": true, ".conf": true, ".toml": true,
	".yaml": true, ".yml": true, ".json": true, ".jsonc": true, ".xml": true, ".html": true, ".htm": true,
	".css": true, ".scss": true, ".less": true, ".js": true, ".mjs": true, ".cjs": true, ".jsx": true,
	".ts": true, ".tsx": true, ".py": true, ".rb": true, ".go": true, ".rs": true, ".java": true, ".kt": true,
	".swift": true, ".c": true, ".h": true, ".cc": true, ".cpp": true, ".hpp": true, ".cs": true, ".php": true,
	".sh": true, ".bash": true, ".zsh": true, ".fish": true, ".sql": true, ".lua": true, ".r": true, ".tex": true,
	".vue": true, ".svelte": true, ".graphql": true, ".proto": true,
}

func ArtifactFileFormat(name, mime string) string {
	if plainTextExtensions[strings.ToLower(path.Ext(name))] || strings.HasPrefix(mime, "text/") {
		return "text"
	}
	return "app"
}

func (s *SpaceArtifactService) storeRoomText(ctx context.Context, spaceID string, content []byte) (string, string, error) {
	digest := sha256.Sum256(content)
	sha := hex.EncodeToString(digest[:])
	size := int64(len(content))
	key := db.NewArtifactObjectKey()
	if err := s.Store.Put(ctx, key, bytes.NewReader(content), LibraryObjectMetadata{
		ByteSize: size, SHA256: sha, MIMEType: db.ArtifactBlobMIME,
	}); err != nil {
		return "", "", err
	}
	kept, err := s.database.EnsureArtifactBlob(ctx, spaceID, key, sha, size)
	if err != nil {
		s.cleanUpObjects(ctx, []string{key}, nil)
		return "", "", err
	}
	if kept != key {
		s.cleanUpObjects(ctx, []string{key}, nil)
	}
	return kept, sha, nil
}

func (s *SpaceArtifactService) saveRoomText(ctx context.Context, userID, spaceID, artifactID string, base int64, content []byte, current bool) (*db.Artifact, int64, error) {
	artifact, err := s.database.Artifact(ctx, userID, spaceID, artifactID)
	if err != nil {
		return nil, 0, err
	}
	if ArtifactFileFormat(artifact.Name, artifact.MIME) != "text" {
		return nil, 0, db.ErrArtifactNotFound
	}
	if len(content) == 0 {
		return nil, 0, db.ErrSpaceInvalid
	}
	digest := sha256.Sum256(content)
	if current && artifact.SHA256 == hex.EncodeToString(digest[:]) {
		return artifact, artifact.CurrentVersion, nil
	}
	if current && base != artifact.Revision {
		return nil, 0, db.ArtifactStaleError{Revision: artifact.Revision}
	}
	key, sha, err := s.storeRoomText(ctx, spaceID, content)
	if err != nil {
		return nil, 0, err
	}
	saved, version, err := s.database.SaveArtifactBlob(ctx, userID, spaceID, artifactID, key, sha, int64(len(content)), base, current)
	if err != nil {
		s.cleanUpObjects(ctx, nil, []string{key})
		return nil, 0, err
	}
	return saved, version, nil
}
