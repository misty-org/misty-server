package api

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
)

const (
	maxPublicArtifactBytes = 5 << 20
	publicArtifactCSP      = "default-src 'none'; sandbox; style-src 'unsafe-inline'; img-src data: https:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
)

type publishedArtifactResponse struct {
	db.PublishedArtifact
	URL string `json:"url"`
}

func publicArtifactsOrigin() (origin, host string, ok bool) {
	raw := strings.TrimRight(strings.TrimSpace(config.Getenv("MISTY_PUBLIC_ARTIFACTS_ORIGIN")), "/")
	if raw == "" {
		return "", "", false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return "", "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", "", false
	}
	if strings.EqualFold(strings.TrimSpace(config.Getenv("MISTY_ENVIRONMENT")), "production") && scheme != "https" {
		return "", "", false
	}
	if apiRaw := strings.TrimSpace(config.Getenv("MISTY_PUBLIC_API_URL")); apiRaw != "" {
		if apiParsed, err := url.Parse(apiRaw); err == nil && apiParsed.Scheme != "" && apiParsed.Host != "" {
			if strings.EqualFold(apiParsed.Scheme, scheme) && strings.EqualFold(apiParsed.Host, parsed.Host) {
				return "", "", false
			}
		}
	}
	return scheme + "://" + parsed.Host, parsed.Host, true
}

func publishedArtifactURL(origin, slug string) string {
	if origin == "" || slug == "" {
		return ""
	}
	return origin + "/public/p/" + slug
}

func (s *SpaceArtifactService) PublishArtifact() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		origin, _, configured := publicArtifactsOrigin()
		if !configured {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"code":  "public_artifacts_not_configured",
				"error": "Public artifact publishing is not configured on this server.",
			})
			return
		}
		var body struct {
			Version int64  `json:"version"`
			Title   string `json:"title"`
		}
		if decodeOptionalJSON(w, r, &body, maxArtifactBodyBytes) != nil {
			return
		}
		pub, err := s.database.CreatePublishedArtifact(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "artifactID"),
			body.Version,
			body.Title,
		)
		if err != nil {
			switch {
			case errors.Is(err, db.ErrArtifactNotPublishable):
				writeJSON(w, http.StatusBadRequest, map[string]string{"code": "unsupported_artifact_type"})
			case errors.Is(err, db.ErrPublishedArtifactLimit):
				writeJSON(w, http.StatusConflict, map[string]string{"code": "publication_limit"})
			default:
				writeArtifactError(w, err)
			}
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusCreated, map[string]any{
			"publication": publishedArtifactResponse{
				PublishedArtifact: *pub,
				URL:               publishedArtifactURL(origin, pub.Slug),
			},
		})
	}
}

func (s *SpaceArtifactService) ListPublishedArtifacts() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok {
			return
		}
		items, err := s.database.ListPublishedArtifacts(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "artifactID"),
		)
		if err != nil {
			writeArtifactError(w, err)
			return
		}
		origin, _, configured := publicArtifactsOrigin()
		out := make([]publishedArtifactResponse, 0, len(items))
		for _, item := range items {
			out = append(out, publishedArtifactResponse{
				PublishedArtifact: item,
				URL:               publishedArtifactURL(origin, item.Slug),
			})
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"publications": out,
			"configured":   configured,
		})
	}
}

func (s *SpaceArtifactService) RevokePublishedArtifact() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		userID, ok := authenticatedUser(w, r, s.database)
		if !ok || !requireDevice(w, r, s.database, userID) {
			return
		}
		err := s.database.RevokePublishedArtifact(
			r.Context(),
			userID,
			chi.URLParam(r, "spaceID"),
			chi.URLParam(r, "artifactID"),
			chi.URLParam(r, "slug"),
		)
		if err != nil {
			if errors.Is(err, db.ErrPublishedArtifactNotFound) {
				writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
				return
			}
			writeArtifactError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *SpaceArtifactService) ServePublicArtifact() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, expectedHost, configured := publicArtifactsOrigin()
		if !configured || !strings.EqualFold(strings.TrimSpace(r.Host), expectedHost) {
			http.NotFound(w, r)
			return
		}
		blob, err := s.database.PublicArtifactBySlug(r.Context(), chi.URLParam(r, "slug"))
		if err != nil {
			if errors.Is(err, db.ErrPublishedArtifactNotFound) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "Unable to load artifact.", http.StatusInternalServerError)
			return
		}
		if blob.ByteSize > maxPublicArtifactBytes {
			http.Error(w, "Artifact is too large to display.", http.StatusRequestEntityTooLarge)
			return
		}
		body, _, err := s.Store.Open(r.Context(), blob.BlobKey)
		if err != nil {
			if errors.Is(err, ErrLibraryObjectNotFound) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "Unable to load artifact.", http.StatusInternalServerError)
			return
		}
		defer body.Close()
		raw, err := io.ReadAll(io.LimitReader(body, maxPublicArtifactBytes+1))
		if err != nil {
			http.Error(w, "Unable to load artifact.", http.StatusInternalServerError)
			return
		}
		if int64(len(raw)) > maxPublicArtifactBytes {
			http.Error(w, "Artifact is too large to display.", http.StatusRequestEntityTooLarge)
			return
		}

		etag := `"` + blob.SHA256 + `"`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", publicArtifactCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
		w.Header().Set("Cache-Control", "public, max-age=60, must-revalidate")
		w.Header().Set("ETag", etag)
		if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if blob.Publication.MIME == "text/markdown" {
			_, _ = w.Write(renderPublishedMarkdownHTML(blob.Publication.Title, raw))
			return
		}
		_, _ = w.Write(raw)
	}
}
