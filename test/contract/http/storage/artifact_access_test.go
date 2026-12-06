package storage

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAStrangerCannotReachAnotherSpacesArtifacts(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "secret.txt", sealed(0, "for members only"))
	base := "/v1/spaces/" + space + "/artifacts"
	item := base + "/" + created.ID
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, base, nil},
		{http.MethodGet, item, nil},
		{http.MethodGet, item + "/content", nil},
		{http.MethodGet, item + "/versions", nil},
		{http.MethodPatch, item, map[string]any{"meta": sealedMeta(0, "mine.txt")}},
		{http.MethodDelete, item, nil},
		{http.MethodPost, item + "/versions/1/restore", nil},
		{http.MethodDelete, item + "/versions/1", nil},
		{http.MethodPost, item + "/versions/clear", nil},
		{http.MethodPost, base + "/uploads", map[string]any{"sha256": digest([]byte("x")), "size": 1}},
	} {
		if code := eve.Do(request.method, request.path, request.body, device()).Code; code != http.StatusForbidden && code != http.StatusNotFound {
			t.Errorf("%s %s by a stranger = %d", request.method, request.path, code)
		}
	}
	ana.Do(http.MethodGet, item, nil).Want(http.StatusOK)
}

func TestAStrangerCannotFinishOrUseSomeoneElsesUpload(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space, other := ana.Space("Studio"), eve.Space("Elsewhere")
	content := sealed(0, "ana's bytes")
	started := startArtifactUpload(ana, space, content)
	ana.Do(http.MethodPut, pathOf(t, started.Single.URL), content).Want(http.StatusOK)
	if code := eve.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads/"+started.ID+"/complete", nil, device()).Code; code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("a stranger completed the upload: %d", code)
	}
	eve.Do(http.MethodPost, "/v1/spaces/"+other+"/artifacts/uploads/"+started.ID+"/complete", nil, device()).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads/"+started.ID+"/complete", nil, device()).Want(http.StatusOK)
	if code := eve.Do(http.MethodPost, "/v1/spaces/"+other+"/artifacts",
		newArtifactBody(t, eve, other, "stolen.txt", started.ID), device()).Code; code < 400 || code >= 500 {
		t.Fatalf("a stranger made an artifact from someone else's upload: %d", code)
	}
}

func TestAMemberAddsVersionsButOnlyTheMakerRemovesThem(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	shareProject(t, ana, space, ben)
	created := createArtifact(t, ana, space, "brief.txt", sealed(0, "ana wrote this"))
	item := "/v1/spaces/" + space + "/artifacts/" + created.ID
	saved := addVersion(t, ben, space, created.ID, sealed(0, "ben improved it"))
	if saved.CurrentVersion != 2 {
		t.Fatalf("ben's save %+v", saved)
	}
	if got := artifactBytes(t, ben, space, created.ID, "?version=1"); string(got) != string(sealed(0, "ana wrote this")) {
		t.Fatalf("ben reads %q", got)
	}
	ben.Do(http.MethodPost, item+"/versions/1/restore", nil, device()).Want(http.StatusOK)
	ben.Do(http.MethodDelete, item+"/versions/2", nil, device()).Want(http.StatusForbidden)
	ben.Do(http.MethodPost, item+"/versions/clear", nil, device()).Want(http.StatusForbidden)
	ben.Do(http.MethodDelete, item, nil, device()).Want(http.StatusForbidden)
	own := createArtifact(t, ben, space, "bens.txt", sealed(0, "ben's own"))
	ben.Do(http.MethodDelete, "/v1/spaces/"+space+"/artifacts/"+own.ID, nil, device()).Want(http.StatusNoContent)
	ana.Do(http.MethodDelete, item, nil, device()).Want(http.StatusNoContent)
}

func TestArtifactRequestsAreCheckedBeforeAnythingIsWritten(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/artifacts"
	body := map[string]any{"sha256": digest([]byte("x")), "size": 1}
	s.Anonymous().Do(http.MethodGet, base, nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPost, base+"/uploads", body, device()).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, base+"/uploads", body).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base+"/uploads", body, apitest.Header{"X-Misty-Device": "laptop"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base+"/uploads", body, device(), apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, base+"/uploads", body, device(), apitest.Header{"Origin": "https://evil.example"}).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, base+"/uploads", map[string]any{"sha256": "nope", "size": 1}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base+"/uploads", map[string]any{"sha256": digest([]byte("x")), "size": 0}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base+"/uploads", map[string]any{"sha256": digest([]byte("x")), "size": int64(6_000_000_000_000)}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base+"/uploads", "{not json", device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, base+"?limit=lots", nil).Want(http.StatusBadRequest)
	landed := uploadArtifactContent(t, ana, space, sealed(0, "checked first"))
	ana.Do(http.MethodPost, base, map[string]any{"id": "not-an-id", "meta": sealedMeta(0, "a.txt"), "upload_id": landed, "project_id": spaceProject(t, ana, space)}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base, map[string]any{"id": newArtifactID(), "name": "a.txt", "mime": "text/plain", "upload_id": landed}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base, map[string]any{"id": newArtifactID(), "meta": sealedMeta(0, "a.txt"), "upload_id": landed}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, base, newArtifactBody(t, ana, space, "a.txt", "upload_"+uuid.NewString()), device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, base+"/"+newArtifactID(), nil).Want(http.StatusNotFound)
	var page struct {
		Artifacts []artifact `json:"artifacts"`
	}
	ana.Do(http.MethodGet, base, nil).Want(http.StatusOK).Decode(&page)
	if len(page.Artifacts) != 0 {
		t.Fatalf("refused creates left artifacts: %+v", page.Artifacts)
	}
	ana.Do(http.MethodPost, base+"/uploads/upload_"+uuid.NewString()+"/complete", nil, device()).Want(http.StatusNotFound)
}

func TestAnUnfinishedUploadCannotBecomeAnArtifact(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := sealed(0, "not here yet")
	started := startArtifactUpload(ana, space, content)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts",
		newArtifactBody(t, ana, space, "early.txt", started.ID), device()).
		Want(http.StatusConflict)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads/"+started.ID+"/complete",
		map[string]any{"parts": []map[string]any{{"number": 1, "etag": "x"}}}, device()).Want(http.StatusBadRequest)
	again := startArtifactUpload(ana, space, content)
	if again.ID != started.ID || again.Present {
		t.Fatalf("starting again gave %+v, want the pending upload %s", again, started.ID)
	}
	ana.Do(http.MethodPut, pathOf(t, again.Single.URL), content).Want(http.StatusOK)
	var created artifact
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts",
		newArtifactBody(t, ana, space, "landed.txt", started.ID), device()).
		Want(http.StatusCreated).Decode(&created)
	present := startArtifactUpload(ana, space, content)
	if !present.Present || present.Single != nil {
		t.Fatalf("content already kept should be present: %+v", present)
	}
	copied := createArtifactFrom(t, ana, space, present.ID)
	if copied.Size != int64(len(content)) {
		t.Fatalf("copy %+v", copied)
	}
}

func TestAnArtifactIDBelongsToOneSpace(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	first, second := ana.Space("First"), ana.Space("Second")
	created := createArtifact(t, ana, first, "one.txt", sealed(0, "one"))
	uploadID := uploadArtifactContent(t, ana, second, sealed(0, "two"))
	ana.Do(http.MethodPost, "/v1/spaces/"+second+"/artifacts",
		map[string]any{"id": created.ID, "meta": sealedMeta(0, "two.txt"), "upload_id": uploadID, "project_id": spaceProject(t, ana, second)}, device()).
		Want(http.StatusConflict)
}

func createArtifactFrom(t *testing.T, p *apitest.Person, spaceID, uploadID string) artifact {
	t.Helper()
	var created artifact
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/artifacts",
		newArtifactBody(t, p, spaceID, "copy.txt", uploadID), device()).
		Want(http.StatusCreated).Decode(&created)
	return created
}

func TestAMemberOutsideTheProjectNeitherSeesNorWritesItsArtifacts(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	created := createArtifact(t, ana, space, "inside.txt", sealed(0, "for the Project only"))
	item := "/v1/spaces/" + space + "/artifacts/" + created.ID
	ben.Do(http.MethodGet, item, nil).Want(http.StatusNotFound)
	ben.Do(http.MethodGet, item+"/content", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodGet, item+"/versions", nil).Want(http.StatusNotFound)
	ben.Do(http.MethodPatch, item, map[string]any{"meta": sealedMeta(0, "outside.txt")}, device()).Want(http.StatusNotFound)
	upload := uploadArtifactContent(t, ben, space, sealed(0, "from outside"))
	ben.Do(http.MethodPost, item+"/versions", map[string]any{"upload_id": upload, "version": 2}, device()).Want(http.StatusNotFound)
	var page struct {
		Artifacts []artifact `json:"artifacts"`
	}
	ben.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts", nil).Want(http.StatusOK).Decode(&page)
	if len(page.Artifacts) != 0 {
		t.Fatalf("someone outside the Project lists %+v", page.Artifacts)
	}
	body := newArtifactBody(t, ana, space, "theirs.txt", upload)
	if code := ben.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts", body, device()).Code; code != http.StatusNotFound {
		t.Fatalf("someone outside the Project made an artifact in it: %d", code)
	}
	if read := readArtifact(ana, space, created.ID); read.VersionCount != 1 {
		t.Fatalf("refused writes changed the artifact: %+v", read)
	}
}
