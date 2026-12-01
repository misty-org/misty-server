package people

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestABannerCanBeSetReplacedReadAndRemoved(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	first := pngOf(t, 300, 100)
	firstVersion := ana.Do(http.MethodPut, "/v1/me/banner", first, pngType).Want(http.StatusOK).Map()["banner_version"].(float64)
	mine := ana.Do(http.MethodGet, "/v1/me/banner", nil).Want(http.StatusOK)
	if !bytes.Equal(mine.Body.Bytes(), first) || mine.Header().Get("Content-Type") != "image/png" {
		t.Fatal("the banner read back differs from the one set")
	}
	if mine.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("a banner is served without nosniff")
	}
	firstTag := mine.Header().Get("ETag")
	ana.Do(http.MethodGet, "/v1/me/banner", nil, apitest.Header{"If-None-Match": firstTag}).Want(http.StatusNotModified)

	second := pngOf(t, 600, 200)
	secondVersion := ana.Do(http.MethodPut, "/v1/me/banner", second, pngType).Want(http.StatusOK).Map()["banner_version"].(float64)
	if secondVersion <= firstVersion {
		t.Fatalf("a new banner did not raise the version: %v then %v", firstVersion, secondVersion)
	}
	theirs := ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/banner", nil, apitest.Header{"If-None-Match": firstTag}).Want(http.StatusOK)
	if !bytes.Equal(theirs.Body.Bytes(), second) {
		t.Fatal("someone else still reads the replaced banner")
	}
	if theirs.Header().Get("ETag") == firstTag {
		t.Fatal("a replaced banner kept its old ETag")
	}
	ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/banner", nil, apitest.Header{"If-None-Match": theirs.Header().Get("ETag")}).Want(http.StatusNotModified)

	if got := ana.Do(http.MethodDelete, "/v1/me/banner", nil).Want(http.StatusOK).Map()["banner_version"]; got != float64(0) {
		t.Fatalf("removing the banner answered version %v", got)
	}
	ana.Do(http.MethodGet, "/v1/me/banner", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodGet, "/v1/people/"+ana.ID+"/banner", nil).Want(http.StatusNotFound)
}
