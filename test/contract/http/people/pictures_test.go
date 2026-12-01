package people

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

var pngType = apitest.Header{"Content-Type": "image/png"}

func TestAnAvatarCanBeSetReadAndRemoved(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	ana.Do(http.MethodGet, "/v1/me/avatar", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/avatar", nil).Want(http.StatusNotFound)
	picture := pngOf(t, 64, 64)
	first := ana.Do(http.MethodPut, "/v1/me/avatar", picture, pngType).Want(http.StatusOK).Map()["avatar_version"].(float64)
	second := ana.Do(http.MethodPut, "/v1/me/avatar", picture, pngType).Want(http.StatusOK).Map()["avatar_version"].(float64)
	if second <= first {
		t.Fatalf("a new avatar did not raise the version: %v then %v", first, second)
	}
	mine := ana.Do(http.MethodGet, "/v1/me/avatar", nil).Want(http.StatusOK)
	if !bytes.Equal(mine.Body.Bytes(), picture) || mine.Header().Get("Content-Type") != "image/png" {
		t.Fatal("the avatar read back differs")
	}
	etag := mine.Header().Get("ETag")
	ana.Do(http.MethodGet, "/v1/me/avatar", nil, apitest.Header{"If-None-Match": etag}).Want(http.StatusNotModified)
	theirs := ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/avatar", nil).Want(http.StatusOK)
	if !bytes.Equal(theirs.Body.Bytes(), picture) {
		t.Fatal("someone else reads a different avatar")
	}
	ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/avatar", nil, apitest.Header{"If-None-Match": etag}).Want(http.StatusNotModified)
	if got := ana.Do(http.MethodDelete, "/v1/me/avatar", nil).Want(http.StatusOK).Map()["avatar_version"]; got != float64(0) {
		t.Fatalf("removing the avatar answered version %v", got)
	}
	ana.Do(http.MethodGet, "/v1/me/avatar", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/avatar", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodGet, "/v1/people/00000000-0000-0000-0000-000000000000/avatar", nil).Want(http.StatusNotFound)
}

func TestAnAvatarMustBeAReasonablePNG(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Do(http.MethodPut, "/v1/me/avatar", []byte{}, pngType).Want(http.StatusRequestEntityTooLarge)
	ana.Do(http.MethodPut, "/v1/me/avatar", make([]byte, 5<<20+10), pngType).Want(http.StatusRequestEntityTooLarge)
	ana.Do(http.MethodPut, "/v1/me/avatar", []byte("GIF89a not a png"), pngType).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/me/avatar", pngOf(t, 4097, 2), pngType).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/me/avatar", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, "/v1/me/avatar", pngOf(t, 8, 8), pngType).Want(http.StatusMethodNotAllowed)
}

func TestPicturesNeedASignedInPerson(t *testing.T) {
	s := apitest.Start(t)
	ana, nobody := s.Person("ana"), s.Anonymous()
	nobody.Do(http.MethodGet, "/v1/me/avatar", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodPut, "/v1/me/avatar", pngOf(t, 8, 8), pngType).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodGet, "/v1/me/banner", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodPut, "/v1/me/banner", pngOf(t, 300, 100), pngType).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodPut, "/v1/me/avatar/decoration", map[string]string{"outline": "#112233"}).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodGet, "/v1/people/"+ana.ID+"/avatar", nil).Want(http.StatusUnauthorized)
	nobody.Do(http.MethodGet, "/v1/people/"+ana.ID+"/banner", nil).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPut, "/v1/me/avatar", pngOf(t, 8, 8), apitest.Header{"Content-Type": "image/png", "X-Misty-CSRF": ""}).Want(http.StatusForbidden)
}

func TestAnAvatarOutlineRoundTripsAndRejectsAnythingElse(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	var saved struct {
		Decoration struct {
			Outline string `json:"outline"`
		} `json:"avatar_decoration"`
	}
	ana.Do(http.MethodPut, "/v1/me/avatar/decoration", map[string]string{"outline": "#A1B2C3"}).Want(http.StatusOK).Decode(&saved)
	if saved.Decoration.Outline != "#a1b2c3" {
		t.Fatalf("saved outline %q", saved.Decoration.Outline)
	}
	for _, bad := range []string{`{"outline":"red"}`, `{"glow":"#ffffff"}`, `[]`, `{"outline":5}`, `{"outline":"` + strings.Repeat(" ", 2000) + `"}`} {
		ana.Do(http.MethodPut, "/v1/me/avatar/decoration", bad).Want(http.StatusBadRequest)
	}
	cleared := ana.Do(http.MethodPut, "/v1/me/avatar/decoration", map[string]any{"outline": nil}).Want(http.StatusOK).Map()
	if outline := cleared["avatar_decoration"].(map[string]any)["outline"]; outline != nil {
		t.Fatalf("clearing the outline left %v", outline)
	}
}

func TestABannerMustBeAThreeToOnePNG(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	ana.Do(http.MethodGet, "/v1/me/banner", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/banner", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodGet, "/v1/people/"+ana.ID+"/banner", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodGet, "/v1/people/00000000-0000-0000-0000-000000000000/banner", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPut, "/v1/me/banner", pngOf(t, 300, 300), pngType).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/me/banner", pngOf(t, 150, 50), pngType).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/me/banner", pngOf(t, 3300, 1100), pngType).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/me/banner", []byte("not a png"), pngType).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, "/v1/me/banner", []byte{}, pngType).Want(http.StatusRequestEntityTooLarge)
	ana.Do(http.MethodDelete, "/v1/me/banner", nil).Want(http.StatusOK)
	ana.Do(http.MethodGet, "/v1/me/banner", nil).Want(http.StatusNotFound)
	s.Anonymous().Do(http.MethodDelete, "/v1/me/banner", nil).Want(http.StatusUnauthorized)
}
