package app

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func createPublishedTestArtifact(t *testing.T, p *apitest.Person, spaceID, name, mime string, content []byte) string {
	t.Helper()
	sum := sha256.Sum256(content)
	var started struct {
		ID      string `json:"upload_id"`
		Present bool   `json:"present"`
		Single  *struct {
			URL string `json:"url"`
		} `json:"single"`
	}
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts/uploads", map[string]any{
		"sha256": hex.EncodeToString(sum[:]),
		"size":   len(content),
	}).Want(http.StatusOK).Decode(&started)
	if !started.Present {
		parsed, err := url.Parse(started.Single.URL)
		if err != nil {
			t.Fatal(err)
		}
		p.Do(http.MethodPut, parsed.Path, content).Want(http.StatusOK)
		p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts/uploads/"+started.ID+"/complete", nil).Want(http.StatusOK)
	}
	id := "art_" + uuid.NewString()
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts", map[string]any{
		"id":        id,
		"name":      name,
		"mime":      mime,
		"upload_id": started.ID,
	}).Want(http.StatusCreated)
	return id
}

func fetchPublicArtifact(router http.Handler, host, slug, ifNoneMatch string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "https://"+host+"/public/p/"+slug, nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestPublishedArtifactsLifecycle(t *testing.T) {
	t.Setenv("MISTY_PUBLIC_API_URL", "https://api.misty.test/v1")
	t.Setenv("MISTY_PUBLIC_ARTIFACTS_ORIGIN", "")

	s := apitest.Start(t)
	owner := s.Person("ana")
	outsider := s.Person("eve")
	space := owner.Space("Publish Lab")

	mdID := createPublishedTestArtifact(t, owner, space, "Notes.md", "text/markdown", []byte("# Hello\n\n<script>alert(1)</script>\n"))
	htmlID := createPublishedTestArtifact(t, owner, space, "demo.html", "text/html", []byte("<!doctype html><h1>Demo</h1>"))
	pngID := createPublishedTestArtifact(t, owner, space, "pic.png", "image/png", []byte("\x89PNG\r\n\x1a\n"))

	mdPubPath := "/v1/spaces/" + space + "/artifacts/" + mdID + "/publications"

	// 1. Unconfigured server returns configured=false on list and 503 on publish.
	var unconfiguredList struct {
		Publications []any `json:"publications"`
		Configured   bool  `json:"configured"`
	}
	owner.Do(http.MethodGet, mdPubPath, nil).Want(http.StatusOK).Decode(&unconfiguredList)
	if unconfiguredList.Configured || len(unconfiguredList.Publications) != 0 {
		t.Fatalf("expected unconfigured empty list, got %+v", unconfiguredList)
	}
	unconfiguredErr := owner.Do(http.MethodPost, mdPubPath, map[string]any{}).Want(http.StatusServiceUnavailable).Map()
	if unconfiguredErr["code"] != "public_artifacts_not_configured" {
		t.Fatalf("unexpected 503 body: %+v", unconfiguredErr)
	}

	// 2. Configure isolated origin and verify non-HTML/Markdown rejection.
	t.Setenv("MISTY_PUBLIC_ARTIFACTS_ORIGIN", "https://artifacts.misty.test")
	pngErr := owner.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/"+pngID+"/publications", map[string]any{}).
		Want(http.StatusBadRequest).Map()
	if pngErr["code"] != "unsupported_artifact_type" {
		t.Fatalf("unexpected png error: %+v", pngErr)
	}

	// 3. Non-member cannot list or publish.
	if code := outsider.Do(http.MethodGet, mdPubPath, nil).Code; code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("outsider list status = %d", code)
	}
	if code := outsider.Do(http.MethodPost, mdPubPath, map[string]any{}).Code; code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("outsider publish status = %d", code)
	}

	// 4. Publish Markdown artifact and verify listing.
	var created struct {
		Publication struct {
			Slug    string `json:"slug"`
			Title   string `json:"title"`
			Version int64  `json:"version"`
			MIME    string `json:"mime"`
			URL     string `json:"url"`
		} `json:"publication"`
	}
	owner.Do(http.MethodPost, mdPubPath, map[string]any{"title": "Release Notes"}).Want(http.StatusCreated).Decode(&created)
	pub := created.Publication
	if pub.Slug == "" || pub.Title != "Release Notes" || pub.MIME != "text/markdown" || pub.URL != "https://artifacts.misty.test/public/p/"+pub.Slug {
		t.Fatalf("unexpected created publication: %+v", pub)
	}

	var listed struct {
		Publications []struct {
			Slug string `json:"slug"`
			URL  string `json:"url"`
		} `json:"publications"`
		Configured bool `json:"configured"`
	}
	owner.Do(http.MethodGet, mdPubPath, nil).Want(http.StatusOK).Decode(&listed)
	if !listed.Configured || len(listed.Publications) != 1 || listed.Publications[0].Slug != pub.Slug {
		t.Fatalf("unexpected listed publications: %+v", listed)
	}

	// 5. Wrong host (main API host) is rejected with 404; isolated host serves sandboxed HTML.
	if rec := fetchPublicArtifact(s.Router, "api.misty.test", pub.Slug, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("wrong host status = %d, want 404", rec.Code)
	}
	rec := fetchPublicArtifact(s.Router, "artifacts.misty.test", pub.Slug, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("isolated host status = %d, want 200", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("missing sandbox CSP: %q", csp)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing security headers: %+v", rec.Header())
	}
	if !strings.Contains(rec.Body.String(), "<h1>Hello</h1>") || strings.Contains(rec.Body.String(), "<script>") {
		t.Fatalf("unexpected rendered markdown body: %s", rec.Body.String())
	}

	// 6. ETag conditional GET returns 304.
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag header")
	}
	if notMod := fetchPublicArtifact(s.Router, "artifacts.misty.test", pub.Slug, etag); notMod.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match status = %d, want 304", notMod.Code)
	}

	// 7. Non-member cannot revoke; owner revokes and subsequent public GET returns 404.
	if code := outsider.Do(http.MethodDelete, mdPubPath+"/"+pub.Slug, nil).Code; code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("outsider revoke status = %d", code)
	}
	owner.Do(http.MethodDelete, mdPubPath+"/"+pub.Slug, nil).Want(http.StatusNoContent)
	if gone := fetchPublicArtifact(s.Router, "artifacts.misty.test", pub.Slug, ""); gone.Code != http.StatusNotFound {
		t.Fatalf("revoked slug status = %d, want 404", gone.Code)
	}
	owner.Do(http.MethodGet, mdPubPath, nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Publications) != 0 {
		t.Fatalf("expected 0 publications after revoke, got %+v", listed.Publications)
	}

	// 8. HTML artifact serves raw HTML with the same strict sandbox CSP.
	var htmlCreated struct {
		Publication struct {
			Slug string `json:"slug"`
		} `json:"publication"`
	}
	owner.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/"+htmlID+"/publications", map[string]any{}).
		Want(http.StatusCreated).Decode(&htmlCreated)
	htmlRec := fetchPublicArtifact(s.Router, "artifacts.misty.test", htmlCreated.Publication.Slug, "")
	if htmlRec.Code != http.StatusOK || !strings.Contains(htmlRec.Body.String(), "<h1>Demo</h1>") || !strings.Contains(htmlRec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("unexpected HTML serve: code=%d csp=%q body=%q", htmlRec.Code, htmlRec.Header().Get("Content-Security-Policy"), htmlRec.Body.String())
	}
}
