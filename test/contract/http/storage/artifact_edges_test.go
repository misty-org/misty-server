package storage

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestEveryArtifactRouteNeedsASignedInPersonAndChangesNeedADevice(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "kept.txt", "text/plain", []byte("kept"))
	base := "/v1/spaces/" + space + "/artifacts"
	item := base + "/" + created.ID
	writes := []struct{ method, path string }{
		{http.MethodPost, base},
		{http.MethodPost, base + "/uploads"},
		{http.MethodPost, base + "/uploads/upload_x/complete"},
		{http.MethodPatch, item},
		{http.MethodDelete, item},
		{http.MethodPost, item + "/versions"},
		{http.MethodPost, item + "/versions/clear"},
		{http.MethodPost, item + "/versions/1/restore"},
		{http.MethodDelete, item + "/versions/1"},
	}
	reads := []string{base, item, item + "/content", item + "/versions"}
	for _, path := range reads {
		s.Anonymous().Do(http.MethodGet, path, nil).Want(http.StatusUnauthorized)
	}
	for _, request := range writes {
		s.Anonymous().Do(request.method, request.path, map[string]string{}, device()).Want(http.StatusUnauthorized)
		ana.Do(request.method, request.path, map[string]string{}).Want(http.StatusBadRequest)
	}
	for _, request := range writes[:6] {
		if request.method == http.MethodDelete || strings.HasSuffix(request.path, "/complete") {
			continue
		}
		ana.Do(request.method, request.path, "{broken", device()).Want(http.StatusBadRequest)
	}
	ana.Do(http.MethodDelete, item+"/versions/0", nil, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, item+"/versions", map[string]string{"upload_id": "upload_x"}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, item, nil).Want(http.StatusOK)
}

func TestCompletingAnUploadReadsItsBodyStrictly(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("strict about bodies")
	started := startArtifactUpload(ana, space, content)
	ana.Do(http.MethodPut, pathOf(t, started.Single.URL), content).Want(http.StatusOK)
	complete := "/v1/spaces/" + space + "/artifacts/uploads/" + started.ID + "/complete"
	ana.Do(http.MethodPost, complete, "{", device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, complete, `{"surprise":true}`, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, complete, `{} {}`, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, complete, "   ", device()).Want(http.StatusOK)
	ana.Do(http.MethodPost, complete, `{"parts":[]}`, device()).Want(http.StatusOK)
}

func TestAnUploadThatFailedVerificationCannotBeCompletedLater(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("will be swapped")
	started := startArtifactUpload(ana, space, content)
	target := pathOf(t, started.Single.URL)
	ana.Do(http.MethodPut, target, content).Want(http.StatusOK)
	corruptStoredObject(t, grantOf(t, target).Key, []byte("swapped"))
	complete := "/v1/spaces/" + space + "/artifacts/uploads/" + started.ID + "/complete"
	ana.Do(http.MethodPost, complete, nil, device()).Want(http.StatusUnprocessableEntity)
	ana.Do(http.MethodPost, complete, nil, device()).Want(http.StatusConflict)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/library/uploads/"+started.ID+"/finalize", nil).Want(http.StatusConflict)
}

func TestContentSomeoneAlreadyKeptReleasesAPendingUpload(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	content := []byte("both of us made this")
	pending := startArtifactUpload(ana, space, content)
	ana.Do(http.MethodPut, pathOf(t, pending.Single.URL), content).Want(http.StatusOK)
	createArtifact(t, ben, space, "bens.txt", "text/plain", content)
	present := startArtifactUpload(ana, space, content)
	if !present.Present || present.ID == pending.ID {
		t.Fatalf("starting again gave %+v", present)
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads/"+pending.ID+"/complete", nil, device()).Want(http.StatusConflict)
	copied := createArtifactFrom(t, ana, space, present.ID)
	if copied.Size != int64(len(content)) {
		t.Fatalf("copy %+v", copied)
	}
}

func TestAnAccountsStorageLimitStopsNewUploads(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	limit := int64(16)
	if err := s.Database.SetAccountLimits(context.Background(), ana.ID, db.AccountLimits{StorageBytes: &limit}); err != nil {
		t.Fatal(err)
	}
	content := []byte("more than sixteen bytes of content")
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads",
		map[string]any{"sha256": digest(content), "size": len(content)}, device()).Want(http.StatusRequestEntityTooLarge)
	if code := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/library/uploads", attachmentBody("big.txt", "text/plain", content)).Code; code < 400 || code >= 500 {
		t.Fatalf("an attachment past the limit = %d", code)
	}
	small := []byte("tiny")
	createArtifact(t, ana, space, "tiny.txt", "text/plain", small)
}

func TestSignedURLsFollowTheAddressTheServerIsReachedAt(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("over https")
	var started artifactUpload
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads",
		map[string]any{"sha256": digest(content), "size": len(content)}, device(), apitest.Header{"X-Forwarded-Proto": "https"}).
		Want(http.StatusOK).Decode(&started)
	if !strings.HasPrefix(started.Single.URL, "https://") {
		t.Fatalf("upload URL %q", started.Single.URL)
	}
}

func TestSignedURLsUseTheConfiguredPublicAddress(t *testing.T) {
	t.Setenv("MISTY_PUBLIC_API_URL", "https://api.misty.test/v1")
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("public address")
	started := startArtifactUpload(ana, space, content)
	if !strings.HasPrefix(started.Single.URL, "https://api.misty.test/v1/blobs/") {
		t.Fatalf("upload URL %q", started.Single.URL)
	}
	ana.Do(http.MethodPut, pathOf(t, started.Single.URL), content).Want(http.StatusOK)
}
