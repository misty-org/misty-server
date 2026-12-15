package api

import (
	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPersonalLibraryHTTP(t *testing.T) {
	f := newArtifactFixture(t, "personal")
	f.artifacts.MountPersonalLibrary(f.router, "")
	t.Setenv("MISTY_PERSONAL_LIBRARY", "0")
	if got := f.call(f.owner, "GET", "/library/personal", nil); got.Code != 404 {
		t.Fatal(got.Code)
	}
	t.Setenv("MISTY_PERSONAL_LIBRARY", "1")
	t.Setenv("MISTY_LIBRARY_LINKS", "1")
	id := "art_" + uuid.NewString()
	target := "/library/personal/" + id
	put := func(body, version string) {
		req := httptest.NewRequest("PUT", target+"?version="+version, strings.NewReader(body))
		req.Header.Set(DeviceHeader, f.owner.device)
		req.Header.Set("X-Misty-Filename", "Poster.md")
		req.Header.Set("X-Misty-Mime", "text/markdown")
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: f.owner.token})
		if key, ok := conversationTestKeys.Load(f.owner.token); ok {
			req.Header.Set("DPoP", key.(*testkit.ProofKey).Proof("PUT", target+"?version="+version, ""))
		}
		rec := httptest.NewRecorder()
		accounts.SessionMiddleware(f.router).ServeHTTP(rec, req)
		a := artifactJSON[db.Artifact](t, rec, 200)
		if a.ID != id || strings.Contains(rec.Body.String(), "library/") {
			t.Fatal(rec.Body.String())
		}
	}
	put("poster-one", "1")
	put("poster-two", "2")
	if got := f.call(f.member, "GET", target+"/content", nil); got.Code != 404 {
		t.Fatal(got.Code)
	}
	grant := artifactJSON[db.LibraryGrant](t, f.call(f.owner, "POST", target+"/grants", map[string]any{"recipient_id": f.member.id, "pinned_version": 1}), 200)
	link := "/library/shared/" + grant.ID + "/content"
	get := f.call(f.member, "GET", link, nil)
	if get.Code != 200 || get.Body.String() != "poster-one" || get.Header().Get("Location") != "" || get.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal(get.Code, get.Header(), get.Body.String())
	}
	if got := f.call(f.outsider, "GET", link, nil); got.Code != 404 {
		t.Fatal(got.Code)
	}
	if got := f.call(f.member, "GET", link+"?version=2", nil); got.Code != 404 {
		t.Fatal(got.Code)
	}
	if got := f.call(f.owner, "DELETE", "/library/grants/"+grant.ID, nil); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if got := f.call(f.member, "GET", link, nil); got.Code != 404 {
		t.Fatal(got.Code)
	}
	in := db.LibraryCopy{Source: db.LibrarySource{Kind: "personal", ID: id, Version: 1}, Destination: f.spaceID, Nonce: uuid.NewString()}
	review := artifactJSON[db.LibraryReview](t, f.call(f.owner, "POST", "/library/copies/review", in), 200)
	in.Confirmation = review.Confirmation
	made := artifactJSON[db.Artifact](t, f.call(f.owner, "POST", "/library/copies", in), 200)
	repeated := artifactJSON[db.Artifact](t, f.call(f.owner, "POST", "/library/copies", in), 200)
	if made.ID != repeated.ID || made.SpaceID != f.spaceID {
		t.Fatal(made, repeated)
	}
	if got := f.call(f.owner, "DELETE", target+"?version=2", nil); got.Code != 200 {
		t.Fatal(got.Code)
	}
	if body := f.content(f.member, made.ID, 1); body != "poster-one" {
		t.Fatal(body)
	}
}
