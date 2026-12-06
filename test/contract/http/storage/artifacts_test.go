package storage

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAMemberSavesAnArtifactAndReadsItBack(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := sealed(0, "first draft of the launch plan")
	created := createArtifact(t, ana, space, "plan.md", content)
	if created.CurrentVersion != 1 || created.LastVersion != 1 || created.VersionCount != 1 || created.Size != int64(len(content)) || created.CreatedBy != ana.ID {
		t.Fatalf("created %+v", created)
	}
	read := readArtifact(ana, space, created.ID)
	if !bytes.Equal(read.Meta, sealedMeta(0, "plan.md")) || read.MetaEpoch != 0 || read.ProjectID != spaceProject(t, ana, space) {
		t.Fatalf("read %+v", read)
	}
	raw := ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID, nil).Want(http.StatusOK).Map()
	for _, gone := range []string{"name", "mime", "path"} {
		if _, found := raw[gone]; found {
			t.Fatalf("an artifact still says its %s in the clear: %v", gone, raw)
		}
	}
	var page struct {
		Artifacts []artifact `json:"artifacts"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts?limit=10", nil).Want(http.StatusOK).Decode(&page)
	if len(page.Artifacts) != 1 || page.Artifacts[0].ID != created.ID || !bytes.Equal(page.Artifacts[0].Meta, read.Meta) {
		t.Fatalf("listed %+v", page.Artifacts)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, content) {
		t.Fatalf("content %q", got)
	}
}

func TestArtifactContentIsServedAsOpaqueBytesUnderItsID(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := sealed(0, "<html>never rendered</html>")
	created := createArtifact(t, ana, space, "page.html", content)
	s.Artifacts.Presigner = nil
	response := ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/content", nil).Want(http.StatusOK)
	if got := response.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("content type %q", got)
	}
	if got := response.Header().Get("Content-Disposition"); !strings.Contains(got, created.ID) || strings.Contains(got, "page.html") {
		t.Fatalf("content disposition %q", got)
	}
	if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("nosniff %q", got)
	}
	if !bytes.Equal(response.Body.Bytes(), content) {
		t.Fatalf("content %q", response.Body.Bytes())
	}
}

func TestCreatingAnArtifactAgainWithTheSameIDReturnsTheFirstOne(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := sealed(0, "only once")
	uploadID := uploadArtifactContent(t, ana, space, content)
	body := newArtifactBody(t, ana, space, "once.txt", uploadID)
	var first, second artifact
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts", body, device()).Want(http.StatusCreated).Decode(&first)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts", body, device()).Want(http.StatusOK).Decode(&second)
	if first.ID != second.ID || second.VersionCount != 1 {
		t.Fatalf("first %+v second %+v", first, second)
	}
}

func TestEverySaveIsANewVersionAndEarlierOnesStayReadable(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "report.txt", sealed(0, "version one"))
	second := addVersion(t, ana, space, created.ID, sealed(0, "version two"))
	third := addVersion(t, ana, space, created.ID, sealed(0, "version three"))
	if second.CurrentVersion != 2 || third.CurrentVersion != 3 || third.LastVersion != 3 || third.VersionCount != 3 {
		t.Fatalf("second %+v third %+v", second, third)
	}
	var listed struct {
		Versions []struct {
			Version int64  `json:"version"`
			Epoch   int64  `json:"epoch"`
			SHA256  string `json:"sha256"`
		} `json:"versions"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/versions", nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Versions) != 3 || listed.Versions[0].Epoch != 0 {
		t.Fatalf("versions %+v", listed.Versions)
	}
	if got := artifactBytes(t, ana, space, created.ID, "?version=1"); !bytes.Equal(got, sealed(0, "version one")) {
		t.Fatalf("version 1 reads %q", got)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, sealed(0, "version three")) {
		t.Fatalf("current reads %q", got)
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/content?version=0", nil).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/content?version=9", nil).Want(http.StatusNotFound)
}

func TestASaveNamesTheVersionItMakesAndARacingOneIsTold(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "plan.md", sealed(0, "one"))
	versions := "/v1/spaces/" + space + "/artifacts/" + created.ID + "/versions"
	upload := uploadArtifactContent(t, ana, space, sealed(0, "two"))
	var saved artifact
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": upload, "version": 2}, device()).Want(http.StatusOK).Decode(&saved)
	if saved.CurrentVersion != 2 || saved.LastVersion != 2 {
		t.Fatalf("saved %+v", saved)
	}
	var retried artifact
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": upload, "version": 2}, device()).Want(http.StatusOK).Decode(&retried)
	if retried.VersionCount != 2 || retried.CurrentVersion != 2 {
		t.Fatalf("a retried save made a version: %+v", retried)
	}
	racing := uploadArtifactContent(t, ana, space, sealed(0, "two, written elsewhere"))
	for _, version := range []int{2, 5} {
		said := ana.Do(http.MethodPost, versions, map[string]any{"upload_id": racing, "version": version}, device()).Want(http.StatusConflict).Map()
		if said["code"] != "version_conflict" || said["last_version"] != float64(2) {
			t.Fatalf("a save at version %d answered %v", version, said)
		}
	}
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": racing}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": racing, "version": 1}, device()).Want(http.StatusBadRequest)
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, sealed(0, "two")) {
		t.Fatalf("a refused save changed the content: %q", got)
	}
}

func TestOnlySealedBytesAndDescriptorsAreKept(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/artifacts"
	plain := uploadArtifactContent(t, ana, space, []byte("plain text that was never sealed"))
	ana.Do(http.MethodPost, base, newArtifactBody(t, ana, space, "plain.txt", plain), device()).Want(http.StatusBadRequest)
	short := uploadArtifactContent(t, ana, space, []byte("MSA1"))
	ana.Do(http.MethodPost, base, newArtifactBody(t, ana, space, "short.txt", short), device()).Want(http.StatusBadRequest)
	upload := uploadArtifactContent(t, ana, space, sealed(0, "sealed"))
	for _, meta := range [][]byte{nil, []byte("plain.txt"), sealed(0, "not a descriptor"), sealedMeta(0, strings.Repeat("n", 64<<10))} {
		body := newArtifactBody(t, ana, space, "x", upload)
		body["meta"] = meta
		if code := ana.Do(http.MethodPost, base, body, device()).Code; code != http.StatusBadRequest && code != http.StatusRequestEntityTooLarge {
			t.Fatalf("a create with descriptor %.20q = %d", meta, code)
		}
	}
	ahead := uploadArtifactContent(t, ana, space, sealed(4, "sealed under a key that doesn't exist yet"))
	said := ana.Do(http.MethodPost, base, newArtifactBody(t, ana, space, "ahead.txt", ahead), device()).Want(http.StatusConflict).Map()
	if said["code"] != "key_rotation_needed" {
		t.Fatalf("content under a future epoch answered %v", said)
	}
	body := newArtifactBody(t, ana, space, "ahead.txt", upload)
	body["meta"] = sealedMeta(4, "ahead.txt")
	ana.Do(http.MethodPost, base, body, device()).Want(http.StatusConflict)
	var page struct {
		Artifacts []artifact `json:"artifacts"`
	}
	ana.Do(http.MethodGet, base, nil).Want(http.StatusOK).Decode(&page)
	if len(page.Artifacts) != 0 {
		t.Fatalf("refused creates left artifacts: %+v", page.Artifacts)
	}
	created := createArtifact(t, ana, space, "kept.txt", sealed(0, "sealed"))
	versions := base + "/" + created.ID + "/versions"
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": plain, "version": 2}, device()).Want(http.StatusBadRequest)
	said = ana.Do(http.MethodPost, versions, map[string]any{"upload_id": ahead, "version": 2}, device()).Want(http.StatusConflict).Map()
	if said["code"] != "key_rotation_needed" {
		t.Fatalf("a version under a future epoch answered %v", said)
	}
	ana.Do(http.MethodPatch, base+"/"+created.ID, map[string]any{"meta": []byte("renamed.txt")}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, base+"/"+created.ID, map[string]any{"meta": sealedMeta(4, "renamed.txt")}, device()).Want(http.StatusConflict)
	if read := readArtifact(ana, space, created.ID); read.VersionCount != 1 || !bytes.Equal(read.Meta, sealedMeta(0, "kept.txt")) {
		t.Fatalf("refused writes changed the artifact: %+v", read)
	}
}

func TestRestoringAVersionMakesItCurrentAndKeepsTheRest(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "logo.svg", sealed(0, "<svg>one</svg>"))
	addVersion(t, ana, space, created.ID, sealed(0, "<svg>two</svg>"))
	base := "/v1/spaces/" + space + "/artifacts/" + created.ID
	var restored artifact
	ana.Do(http.MethodPost, base+"/versions/1/restore", nil, device()).Want(http.StatusOK).Decode(&restored)
	if restored.CurrentVersion != 1 || restored.LastVersion != 2 || restored.VersionCount != 2 {
		t.Fatalf("restored %+v", restored)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, sealed(0, "<svg>one</svg>")) {
		t.Fatalf("after restore %q", got)
	}
	ana.Do(http.MethodPost, base+"/versions/1/restore", nil, device()).Want(http.StatusOK)
	ana.Do(http.MethodPost, base+"/versions/7/restore", nil, device()).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, base+"/versions/x/restore", nil, device()).Want(http.StatusBadRequest)
	if next := addVersion(t, ana, space, created.ID, sealed(0, "<svg>three</svg>")); next.CurrentVersion != 3 {
		t.Fatalf("a save after a restore %+v", next)
	}
}

func TestDeletingVersionsKeepsTheCurrentOne(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "song.txt", sealed(0, "verse"))
	addVersion(t, ana, space, created.ID, sealed(0, "verse and chorus"))
	addVersion(t, ana, space, created.ID, sealed(0, "verse, chorus and bridge"))
	base := "/v1/spaces/" + space + "/artifacts/" + created.ID
	ana.Do(http.MethodDelete, base+"/versions/3", nil, device()).Want(http.StatusConflict)
	ana.Do(http.MethodDelete, base+"/versions/1", nil, device()).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, base+"/content?version=1", nil).Want(http.StatusNotFound)
	var cleared artifact
	ana.Do(http.MethodPost, base+"/versions/clear", nil, device()).Want(http.StatusOK).Decode(&cleared)
	if cleared.VersionCount != 1 || cleared.CurrentVersion != 3 {
		t.Fatalf("cleared %+v", cleared)
	}
	ana.Do(http.MethodPost, base+"/versions/clear", nil, device()).Want(http.StatusOK)
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, sealed(0, "verse, chorus and bridge")) {
		t.Fatalf("after clearing %q", got)
	}
}

func TestChangingTheDescriptorAndDeletingAnArtifact(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "draft.txt", sealed(0, "words"))
	base := "/v1/spaces/" + space + "/artifacts/" + created.ID
	renamed := sealedMeta(0, "final.txt")
	var changed artifact
	ana.Do(http.MethodPatch, base, map[string]any{"meta": renamed}, device()).Want(http.StatusOK).Decode(&changed)
	if !bytes.Equal(changed.Meta, renamed) || changed.CurrentVersion != 1 {
		t.Fatalf("changed %+v", changed)
	}
	ana.Do(http.MethodPatch, base, map[string]any{"meta": renamed}, device()).Want(http.StatusOK)
	ana.Do(http.MethodPatch, base, map[string]string{"name": "final.txt"}, device()).Want(http.StatusBadRequest)
	ana.Do(http.MethodDelete, base, nil, device()).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, base, nil).Want(http.StatusNotFound)
	ana.Do(http.MethodGet, base+"/versions", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodDelete, base, nil, device()).Want(http.StatusNotFound)
}
