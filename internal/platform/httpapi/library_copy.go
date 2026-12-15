package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"lukechampine.com/blake3"
)

var libraryStageSlots = make(chan struct{}, 4)

func (s *SpaceArtifactService) uploadPersonal(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
	version, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	id := chi.URLParam(r, "id")
	if err != nil || version < 1 || !db.ValidArtifactID(id) {
		return nil, db.ErrLibraryInvalid
	}
	// Keep names and types out of access logs.
	name, err := url.PathUnescape(r.Header.Get("X-Misty-Filename"))
	if err != nil || name == "" || len(name) > 1024 {
		return nil, db.ErrLibraryInvalid
	}
	in := db.PersonalArtifactInput{ID: id, Version: version, Name: name, MIME: r.Header.Get("X-Misty-Mime")}
	return s.stageLibraryFile(r.Context(), func(dst io.Writer) error {
		_, err := io.Copy(dst, http.MaxBytesReader(w, r.Body, artifactSingleUploadMaxBytes))
		if err != nil {
			return db.ErrLibraryInvalid
		}
		return nil
	}, 0, "", func(key, sha string, size int64) (db.Artifact, error) {
		in.ObjectKey, in.SHA256, in.Size = key, sha, size
		return s.database.SavePersonalArtifact(r.Context(), actor, in)
	})
}

func (s *SpaceArtifactService) copyLibrary(commit bool) personalHandler {
	return func(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
		var in db.LibraryCopy
		if decodeStrictJSONWithLimit(w, r, &in, maxArtifactBodyBytes) != nil {
			return nil, db.ErrLibraryInvalid
		}
		review, err := s.database.ReviewLibraryCopy(r.Context(), actor, in)
		if err != nil {
			return nil, err
		}
		if !commit {
			return review, nil
		}
		if review.Confirmation != in.Confirmation {
			return nil, db.ErrLibraryConflict
		}
		if review.Size <= 0 || review.Size > artifactSingleUploadMaxBytes {
			return nil, db.ErrLibraryQuota
		}
		return s.stageLibraryFile(r.Context(), func(dst io.Writer) error {
			if len(review.Response) > 0 {
				_, err := dst.Write(review.Response)
				return err
			}
			if len(review.Chunks) > 0 {
				return s.writeOutputChunks(r.Context(), actor, in.Source, review, dst)
			}
			body, _, err := s.Store.Open(r.Context(), review.Key)
			if err != nil {
				return err
			}
			defer body.Close()
			_, err = io.Copy(dst, io.LimitReader(body, review.Size+1))
			return err
		}, review.Size, review.SHA256, func(key, sha string, _ int64) (db.Artifact, error) {
			return s.database.CommitLibraryCopy(r.Context(), actor, in, key, sha)
		})
	}
}

func (s *SpaceArtifactService) writeOutputChunks(ctx context.Context, actor string, src db.LibrarySource, review db.LibraryReview, dst io.Writer) error {
	remaining := review.Size
	for _, hash := range review.Chunks {
		chunk, err := s.database.AgentChunk(ctx, actor, src.SpaceID, src.ConversationID, src.ID, hash)
		if err != nil {
			return err
		}
		if chunk.Size <= 0 || chunk.Size > db.MaxAgentChunkBytes || chunk.Size > remaining {
			return db.ErrArtifactBlobMissing
		}
		body, _, err := s.Store.Open(ctx, chunk.ObjectKey)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(body, chunk.Size+1))
		body.Close()
		if err != nil {
			return err
		}
		sum := blake3.Sum256(data)
		if int64(len(data)) != chunk.Size || hex.EncodeToString(sum[:]) != hash {
			return db.ErrArtifactBlobMissing
		}
		if _, err = dst.Write(data); err != nil {
			return err
		}
		remaining -= chunk.Size
	}
	if remaining != 0 {
		return db.ErrArtifactBlobMissing
	}
	return nil
}

// Bound staging memory and never keep a database transaction open across object I/O.
func (s *SpaceArtifactService) stageLibraryFile(ctx context.Context, write func(io.Writer) error, expected int64, expectedSHA string, commit func(string, string, int64) (db.Artifact, error)) (db.Artifact, error) {
	select {
	case libraryStageSlots <- struct{}{}:
		defer func() { <-libraryStageSlots }()
	case <-ctx.Done():
		return db.Artifact{}, ctx.Err()
	}
	f, err := os.CreateTemp("", "misty-library-*")
	if err != nil {
		return db.Artifact{}, err
	}
	defer f.Close()
	if err = os.Remove(f.Name()); err != nil {
		defer os.Remove(f.Name())
	}
	h := sha256.New()
	if err = write(io.MultiWriter(f, h)); err != nil {
		return db.Artifact{}, err
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return db.Artifact{}, err
	}
	if size < 1 || size > artifactSingleUploadMaxBytes {
		return db.Artifact{}, db.ErrLibraryInvalid
	}
	digest := hex.EncodeToString(h.Sum(nil))
	if expected > 0 && expected != size || expectedSHA != "" && expectedSHA != digest {
		return db.Artifact{}, db.ErrArtifactBlobMissing
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return db.Artifact{}, err
	}
	key := db.NewArtifactObjectKey()
	if err = s.Store.Put(ctx, key, f, LibraryObjectMetadata{ByteSize: size, SHA256: digest, MIMEType: db.ArtifactBlobMIME}); err != nil {
		return db.Artifact{}, err
	}
	saved, err := commit(key, digest, size)
	if err != nil {
		// An interrupted COMMIT can have succeeded. Check from a new connection
		// before removing an object that might now back an immutable version.
		used, checkErr := s.database.LibraryObjectRegistered(context.WithoutCancel(ctx), key)
		if checkErr == nil && !used {
			s.cleanUpObjects(ctx, []string{key}, nil)
		}
	} else if saved.BlobKey != key {
		s.cleanUpObjects(ctx, []string{key}, nil)
	}
	return saved, err
}
