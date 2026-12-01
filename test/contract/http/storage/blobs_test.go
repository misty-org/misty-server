package storage

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestASignedUploadURLTakesOnlyTheBytesItWasSignedFor(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("exactly these bytes")
	started := startArtifactUpload(ana, space, content)
	target := pathOf(t, started.Single.URL)
	ana.Do(http.MethodPut, target, []byte("too short")).Want(http.StatusBadRequest)
	ana.Do(http.MethodPut, target, []byte("exactly these bytez")).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, target, nil).Want(http.StatusForbidden)
	complete := "/v1/spaces/" + space + "/artifacts/uploads/" + started.ID + "/complete"
	ana.Do(http.MethodPost, complete, nil, device()).Want(http.StatusConflict)
	s.Anonymous().Do(http.MethodPut, target, content).Want(http.StatusOK)
	ana.Do(http.MethodPost, complete, nil, device()).Want(http.StatusOK)
	ana.Do(http.MethodPost, complete, nil, device()).Want(http.StatusOK)
}

func TestATamperedBlobTokenIsRefused(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("signed and sealed")
	started := startArtifactUpload(ana, space, content)
	target := pathOf(t, started.Single.URL)
	token := target[strings.LastIndex(target, "/")+1:]
	for _, forged := range []string{tamper(token), "no-dot-here", "!!!.AAAA", strings.Split(token, ".")[0] + ".!!!"} {
		s.Anonymous().Do(http.MethodPut, "/v1/blobs/"+forged, content).Want(http.StatusForbidden)
		s.Anonymous().Do(http.MethodGet, "/v1/blobs/"+forged, nil).Want(http.StatusForbidden)
	}
}

func TestAnExpiredOrForeignBlobGrantIsRefused(t *testing.T) {
	s, key := startWithBlobKey(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("a short life")
	started := startArtifactUpload(ana, space, content)
	signed := grantOf(t, pathOf(t, started.Single.URL))
	expired := signed
	expired.Expires = time.Now().Add(-time.Minute).Unix()
	anyone := s.Anonymous()
	anyone.Do(http.MethodPut, "/v1/blobs/"+signGrant(t, key, expired), content).Want(http.StatusForbidden)
	outside := signed
	outside.Key = "../../etc/passwd"
	anyone.Do(http.MethodPut, "/v1/blobs/"+signGrant(t, key, outside), content).Want(http.StatusForbidden)
	missing := grant{Method: http.MethodGet, Key: "library/0123456789abcdef0123456789abcdef", Expires: time.Now().Add(time.Minute).Unix()}
	anyone.Do(http.MethodGet, "/v1/blobs/"+signGrant(t, key, missing), nil).Want(http.StatusNotFound)
	anyone.Do(http.MethodHead, "/v1/blobs/"+signGrant(t, key, missing), nil).Want(http.StatusNotFound)
	anyone.Do(http.MethodPut, "/v1/blobs/"+signGrant(t, key, signed), content).Want(http.StatusOK)
	read := grant{Method: http.MethodGet, Key: signed.Key, Expires: time.Now().Add(time.Minute).Unix(), Filename: "short life.txt"}
	response := anyone.Do(http.MethodGet, "/v1/blobs/"+signGrant(t, key, read), nil).Want(http.StatusOK)
	if response.Body.String() != string(content) || !strings.Contains(response.Header().Get("Content-Disposition"), "short life") ||
		response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("read %q with %v", response.Body.String(), response.Header())
	}
	head := anyone.Do(http.MethodHead, "/v1/blobs/"+signGrant(t, key, read), nil).Want(http.StatusOK)
	if head.Body.Len() != 0 {
		t.Fatalf("HEAD returned a body of %d bytes", head.Body.Len())
	}
	late := read
	late.Expires = time.Now().Add(-time.Second).Unix()
	anyone.Do(http.MethodGet, "/v1/blobs/"+signGrant(t, key, late), nil).Want(http.StatusForbidden)
}

func TestAStoredObjectThatNoLongerMatchesIsNotAccepted(t *testing.T) {
	s, key := startWithBlobKey(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("the original bytes")
	started := startArtifactUpload(ana, space, content)
	target := pathOf(t, started.Single.URL)
	ana.Do(http.MethodPut, target, content).Want(http.StatusOK)
	corruptStoredObject(t, grantOf(t, target).Key, []byte("swapped behind our back"))
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads/"+started.ID+"/complete", nil, device()).
		Want(http.StatusUnprocessableEntity)
	read := grant{Method: http.MethodGet, Key: grantOf(t, target).Key, Expires: time.Now().Add(time.Minute).Unix()}
	s.Anonymous().Do(http.MethodGet, "/v1/blobs/"+signGrant(t, key, read), nil).Want(http.StatusNotFound)
}
