package api

import (
	"github.com/misty-org/misty-server/internal/platform/config"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
)

type personalHandler func(http.ResponseWriter, *http.Request, string) (any, error)

func (s *SpaceArtifactService) MountPersonalLibrary(router chi.Router, prefix string) {
	mount := func(method, path string, handler personalHandler) {
		router.MethodFunc(method, prefix+"/library"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			if config.Getenv("MISTY_PERSONAL_LIBRARY") != "1" {
				http.NotFound(w, r)
				return
			}
			actor, ok := authenticatedUser(w, r, s.database)
			if !ok {
				return
			}
			data, err := handler(w, r, actor)
			if err != nil {
				writeArtifactError(w, err)
				return
			}
			if data != nil {
				writeJSON(w, http.StatusOK, data)
			}
		})
	}
	mount("GET", "/destinations", func(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
		return s.database.LibraryDestinations(r.Context(), actor)
	})
	mount("GET", "/personal", func(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
		return s.database.PersonalArtifacts(r.Context(), actor, r.URL.Query().Get("q"), r.URL.Query().Get("cursor"))
	})
	mount("PUT", "/personal/{id}", s.uploadPersonal)
	mount("DELETE", "/personal/{id}", func(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
		version, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
		if err != nil || version < 1 {
			return nil, db.ErrLibraryInvalid
		}
		keys, err := s.database.DeletePersonalArtifact(r.Context(), actor, chi.URLParam(r, "id"), version)
		if err != nil {
			return nil, err
		}
		s.cleanUpObjects(r.Context(), nil, keys)
		return map[string]bool{"deleted": true}, nil
	})
	mount("GET", "/personal/{id}/content", func(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
		var version int64
		if raw := r.URL.Query().Get("version"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 1 {
				return nil, db.ErrLibraryInvalid
			}
			version = n
		}
		a, v, err := s.database.PersonalArtifactContent(r.Context(), actor, chi.URLParam(r, "id"), version)
		if err != nil {
			return nil, err
		}
		return nil, s.servePrivateFile(w, r, actor, a.Name, v.BlobKey, v.Size, "", 0)
	})
	mount("POST", "/copies/review", s.copyLibrary(false))
	mount("POST", "/copies", s.copyLibrary(true))
	mount("POST", "/personal/{id}/grants", func(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
		if config.Getenv("MISTY_LIBRARY_LINKS") != "1" {
			return nil, db.ErrLibraryNotFound
		}
		var in struct {
			Recipient string `json:"recipient_id"`
			Username  string `json:"username"`
			Version   int64  `json:"pinned_version"`
		}
		if decodeStrictJSONWithLimit(w, r, &in, maxArtifactBodyBytes) != nil {
			return nil, db.ErrLibraryInvalid
		}
		if in.Username != "" {
			if in.Recipient != "" || len(in.Username) > 128 {
				return nil, db.ErrLibraryInvalid
			}
			user, err := s.database.LibraryRecipient(r.Context(), actor, in.Username)
			if err != nil {
				return nil, err
			}
			in.Recipient = user
		}
		return s.database.CreateLibraryGrant(r.Context(), actor, chi.URLParam(r, "id"), in.Recipient, in.Version)
	})
	mount("GET", "/personal/{id}/grants", func(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
		return s.database.LibraryGrants(r.Context(), actor, chi.URLParam(r, "id"))
	})
	mount("DELETE", "/grants/{grantID}", func(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
		return map[string]bool{"revoked": true}, s.database.RevokeLibraryGrant(r.Context(), actor, chi.URLParam(r, "grantID"))
	})
	mount("GET", "/shared", func(_ http.ResponseWriter, r *http.Request, actor string) (any, error) {
		if config.Getenv("MISTY_LIBRARY_LINKS") != "1" {
			return nil, db.ErrLibraryNotFound
		}
		return s.database.LibraryGrants(r.Context(), actor, "")
	})
	mount("GET", "/shared/{grantID}/content", func(w http.ResponseWriter, r *http.Request, actor string) (any, error) {
		if config.Getenv("MISTY_LIBRARY_LINKS") != "1" || r.URL.RawQuery != "" {
			return nil, db.ErrLibraryNotFound
		}
		g, err := s.database.SharedLibraryContent(r.Context(), actor, chi.URLParam(r, "grantID"))
		if err != nil {
			return nil, err
		}
		return nil, s.servePrivateFile(w, r, actor, g.Name, g.Key, g.Size, g.ID, g.Version)
	})
}

// No presigned URLs or cached derivatives for revocable links. Verify the same
// grant and content after opening storage, before writing response headers.
func (s *SpaceArtifactService) servePrivateFile(w http.ResponseWriter, r *http.Request, actor, name, key string, size int64, grantID string, version int64) error {
	body, meta, err := s.Store.Open(r.Context(), key)
	if err != nil {
		return err
	}
	defer body.Close()
	if meta.ByteSize != size {
		return db.ErrArtifactBlobMissing
	}
	headers := func() {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	if grantID == "" {
		headers()
		_, _ = io.CopyN(w, body, size)
		return nil
	}
	return serveRevocableFile(w, body, size, headers, func() error {
		if config.Getenv("MISTY_LIBRARY_LINKS") != "1" || config.Getenv("MISTY_PERSONAL_LIBRARY") != "1" {
			return db.ErrLibraryNotFound
		}
		g, err := s.database.SharedLibraryContent(r.Context(), actor, grantID)
		if err != nil {
			return err
		}
		if g.Key != key || g.Version != version || g.Size != size || g.Name != name {
			return db.ErrLibraryConflict
		}
		return nil
	})
}

// An object read can wait on remote storage. Check access after each bounded
// read, before releasing bytes. Once streaming starts, leave Content-Length
// unsatisfied on revocation instead of appending an error to the file.
func serveRevocableFile(w http.ResponseWriter, source io.Reader, size int64, headers func(), authorize func() error) error {
	if size <= 0 {
		return db.ErrArtifactBlobMissing
	}
	buffer := make([]byte, min(size, 512<<10))
	for remaining := size; remaining > 0; {
		chunk := buffer[:min(remaining, int64(len(buffer)))]
		if _, err := io.ReadFull(source, chunk); err != nil {
			if remaining == size {
				return db.ErrArtifactBlobMissing
			}
			return nil
		}
		if err := authorize(); err != nil {
			if remaining == size {
				return err
			}
			return nil
		}
		if remaining == size {
			headers()
		}
		if n, err := w.Write(chunk); err != nil || n != len(chunk) {
			return nil
		}
		remaining -= int64(len(chunk))
	}
	return nil
}
