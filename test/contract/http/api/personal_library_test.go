package api

import (
	"database/sql"
	"encoding/json"
	"github.com/google/uuid"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func personalLibraryForSharing(t *testing.T) (*artifactFixture, string, string) {
	t.Helper()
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
	return f, id, target
}

func TestPersonalLibraryHTTP(t *testing.T) {
	f, id, target := personalLibraryForSharing(t)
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

func TestPersonalLibraryHTTPExpiringGrant(t *testing.T) {
	f, _, target := personalLibraryForSharing(t)
	member, err := f.database.GetUserByID(f.member.id)
	if err != nil {
		t.Fatal(err)
	}
	create := target + "/grants/expiring"
	req := map[string]any{"username": member.Username, "pinned_version": 1, "ttl_seconds": 3600}
	check := func(actor artifactTestPerson, method, path string, body any, status int) {
		t.Helper()
		r := f.call(actor, method, path, body)
		if r.Code != status {
			t.Fatalf("%s %s: got %d, expected %d: %s", method, path, r.Code, status, r.Body.String())
		}
	}
	check(f.owner, "POST", target+"/grants", req, 400)
	for _, bad := range []any{nil, 0, 1, -1, 3600.5, "3600", 2592001} {
		check(f.owner, "POST", create, map[string]any{"recipient_id": f.member.id, "ttl_seconds": bad}, 400)
	}
	t.Setenv("MISTY_LIBRARY_LINKS", "0")
	check(f.owner, "POST", create, req, 404)
	t.Setenv("MISTY_LIBRARY_LINKS", "1")
	share := f.call(f.owner, "POST", create, req)
	g := artifactJSON[db.LibraryGrant](t, share, 200)
	if g.ExpiresAt == nil || g.ExpiresAt.Location() != time.UTC || !g.Pinned || g.Version != 1 || g.Recipient != f.member.id {
		t.Fatal(g)
	}
	patch, link := "/library/grants/"+g.ID, "/library/shared/"+g.ID+"/content"
	check(f.owner, "POST", create, req, 409)
	check(f.owner, "POST", target+"/grants", map[string]any{"recipient_id": f.member.id, "pinned_version": 1}, 409)
	check(f.outsider, "GET", link, nil, 404)
	for _, invalid := range []any{map[string]any{}, map[string]any{"ttl_seconds": nil}, map[string]any{"ttl_seconds": 1}, req, json.RawMessage(`{"ttl_seconds":3600,"ttl_seconds":0}`)} {
		check(f.owner, "PATCH", patch, invalid, 400)
	}
	indefinite := map[string]any{"ttl_seconds": 0}
	check(f.member, "PATCH", patch, indefinite, 404)
	check(f.outsider, "PATCH", patch, indefinite, 404)
	t.Setenv("MISTY_LIBRARY_LINKS", "0")
	check(f.owner, "PATCH", patch, indefinite, 404)
	t.Setenv("MISTY_LIBRARY_LINKS", "1")
	changed := artifactJSON[db.LibraryGrant](t, f.call(f.owner, "PATCH", patch, indefinite), 200)
	if changed.ID != g.ID || changed.ExpiresAt != nil {
		t.Fatal(changed)
	}
	updated := artifactJSON[db.LibraryGrant](t, f.call(f.owner, "PATCH", patch, map[string]int{"ttl_seconds": 604800}), 200)
	if updated.ID != g.ID || updated.ExpiresAt == nil || !updated.ExpiresAt.After(*g.ExpiresAt) {
		t.Fatal(updated)
	}
	for _, rows := range [][]db.LibraryGrant{
		artifactJSON[[]db.LibraryGrant](t, f.call(f.owner, "GET", target+"/grants", nil), 200),
		artifactJSON[[]db.LibraryGrant](t, f.call(f.member, "GET", "/library/shared", nil), 200),
	} {
		if len(rows) != 1 || rows[0].ExpiresAt == nil || !rows[0].ExpiresAt.Equal(*updated.ExpiresAt) {
			t.Fatal(rows)
		}
	}
	if got := f.call(f.member, "GET", link, nil); got.Code != 200 || got.Body.String() != "poster-one" {
		t.Fatal("pinned version", got.Code)
	}
	// Exercise the authorization boundary using the database's own clock.
	err = f.database.SpaceTx(f.ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(f.ctx, `UPDATE personal_library_grants SET expires_at=clock_timestamp()+interval '50 milliseconds' WHERE id=$1`, g.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(f.ctx, `SELECT pg_sleep(0.08)`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	check(f.owner, "PATCH", patch, indefinite, 404)
	if got := f.call(f.member, "GET", link, nil); got.Code != 404 || got.Header().Get("Content-Disposition") != "" || strings.Contains(got.Body.String(), "poster-one") {
		t.Fatal("expired bytes", got.Code)
	}
	fresh := artifactJSON[db.LibraryGrant](t, f.call(f.owner, "POST", create, req), 200)
	if fresh.ID == g.ID {
		t.Fatal("stale grant reused")
	}
	check(f.member, "GET", link, nil, 404)
	check(f.member, "GET", "/library/shared/"+fresh.ID+"/content", nil, 200)
}
