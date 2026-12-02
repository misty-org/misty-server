package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAvatarAskedByVersionIsImmutable(t *testing.T) {
	store := NewMemoryLibraryObjectStore()
	sum := sha256.Sum256([]byte("png"))
	if err := store.Put(context.Background(), "avatars/user-0001", strings.NewReader("png"), LibraryObjectMetadata{ByteSize: 3, SHA256: hex.EncodeToString(sum[:]), MIMEType: "image/png"}); err != nil {
		t.Fatal(err)
	}

	versioned := httptest.NewRecorder()
	serveAvatarObject(versioned, httptest.NewRequest(http.MethodGet, "/people/a/avatar?v=7", nil), store, "avatars/user-0001", 7)
	if versioned.Code != http.StatusOK || versioned.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" {
		t.Fatalf("versioned avatar: %d %q", versioned.Code, versioned.Header().Get("Cache-Control"))
	}

	stale := httptest.NewRecorder()
	serveAvatarObject(stale, httptest.NewRequest(http.MethodGet, "/people/a/avatar?v=6", nil), store, "avatars/user-0001", 7)
	if stale.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("an older version must be checked again, got %q", stale.Header().Get("Cache-Control"))
	}
}

func TestAvatarNotModifiedNeverOpensStorage(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/people/a/avatar?v=7", nil)
	request.Header.Set("If-None-Match", `"avatar-7"`)
	response := httptest.NewRecorder()
	serveAvatarObject(response, request, NewMemoryLibraryObjectStore(), "avatars/missing-01", 7)
	if response.Code != http.StatusNotModified {
		t.Fatalf("expected 304 without reading storage, got %d", response.Code)
	}
}

func TestMissingAvatarIsNeverCached(t *testing.T) {
	response := httptest.NewRecorder()
	serveAvatarObject(response, httptest.NewRequest(http.MethodGet, "/people/a/avatar?v=7", nil), NewMemoryLibraryObjectStore(), "avatars/missing-01", 7)
	if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("ETag") != "" {
		t.Fatalf("missing avatar: %d %q %q", response.Code, response.Header().Get("Cache-Control"), response.Header().Get("ETag"))
	}
}

func TestPeopleAvatarsShareOneRateLimit(t *testing.T) {
	if got := NormalizeRateLimitPath("/v1/people/0b8c9a2e-6f61-4b2a-9d43-3c1f2a7b9e10/avatar"); got != "/people/{userID}/avatar" {
		t.Fatalf("got %q", got)
	}
	if NewAPIRateLimiter().policyFor(http.MethodGet, "/people/{userID}/avatar").Limit != avatarReadLimit {
		t.Fatal("people's avatars should have their own read limit")
	}
}
