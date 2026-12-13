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
	content := []byte("first draft of the launch plan")
	created := createArtifact(t, ana, space, "plan.md", content)
	if created.CurrentVersion != 1 || created.LastVersion != 1 || created.VersionCount != 1 || created.Size != int64(len(content)) || created.CreatedBy != ana.ID {
		t.Fatalf("created %+v", created)
	}
	read := readArtifact(ana, space, created.ID)
	if read.Name != "plan.md" || read.MIME != "text/plain" || read.Path != "" || read.ProjectID != spaceProject(t, ana, space) {
		t.Fatalf("read %+v", read)
	}
	raw := ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID, nil).Want(http.StatusOK).Map()
	for _, gone := range []string{"meta", "meta_epoch", "epoch", "sealed"} {
		if _, found := raw[gone]; found {
			t.Fatalf("an artifact still carries %s: %v", gone, raw)
		}
	}
	var page struct {
		Artifacts []artifact `json:"artifacts"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts?limit=10", nil).Want(http.StatusOK).Decode(&page)
	if len(page.Artifacts) != 1 || page.Artifacts[0].ID != created.ID || page.Artifacts[0].Name != read.Name {
		t.Fatalf("listed %+v", page.Artifacts)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, content) {
		t.Fatalf("content %q", got)
	}
}

func TestArtifactContentIsAlwaysADownloadUnderItsName(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("<html>never rendered</html>")
	uploadID := uploadArtifactContent(t, ana, space, content)
	body := newArtifactBody(t, ana, space, "page.html", uploadID)
	body["mime"] = "text/html"
	var created artifact
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts", body).Want(http.StatusCreated).Decode(&created)
	s.Artifacts.Presigner = nil
	response := ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/content", nil).Want(http.StatusOK)
	if got := response.Header().Get("Content-Type"); got != "text/html" {
		t.Fatalf("content type %q", got)
	}
	if got := response.Header().Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") || !strings.Contains(got, "page.html") {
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
	content := []byte("only once")
	uploadID := uploadArtifactContent(t, ana, space, content)
	body := newArtifactBody(t, ana, space, "once.txt", uploadID)
	var first, second artifact
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts", body).Want(http.StatusCreated).Decode(&first)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts", body).Want(http.StatusOK).Decode(&second)
	if first.ID != second.ID || second.VersionCount != 1 {
		t.Fatalf("first %+v second %+v", first, second)
	}
}

func TestEverySaveIsANewVersionAndEarlierOnesStayReadable(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "report.txt", []byte("version one"))
	second := addVersion(t, ana, space, created.ID, []byte("version two"))
	third := addVersion(t, ana, space, created.ID, []byte("version three"))
	if second.CurrentVersion != 2 || third.CurrentVersion != 3 || third.LastVersion != 3 || third.VersionCount != 3 {
		t.Fatalf("second %+v third %+v", second, third)
	}
	var listed struct {
		Versions []struct {
			Version int64  `json:"version"`
			SHA256  string `json:"sha256"`
		} `json:"versions"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/versions", nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Versions) != 3 || listed.Versions[0].Version != 3 || listed.Versions[2].SHA256 != digest([]byte("version one")) {
		t.Fatalf("versions %+v", listed.Versions)
	}
	if got := artifactBytes(t, ana, space, created.ID, "?version=1"); !bytes.Equal(got, []byte("version one")) {
		t.Fatalf("version 1 reads %q", got)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, []byte("version three")) {
		t.Fatalf("current reads %q", got)
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/content?version=0", nil).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/content?version=9", nil).Want(http.StatusNotFound)
}

func TestASaveNamesTheVersionItMakesAndARacingOneIsTold(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "plan.md", []byte("one"))
	versions := "/v1/spaces/" + space + "/artifacts/" + created.ID + "/versions"
	upload := uploadArtifactContent(t, ana, space, []byte("two"))
	var saved artifact
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": upload, "version": 2}).Want(http.StatusOK).Decode(&saved)
	if saved.CurrentVersion != 2 || saved.LastVersion != 2 {
		t.Fatalf("saved %+v", saved)
	}
	var retried artifact
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": upload, "version": 2}).Want(http.StatusOK).Decode(&retried)
	if retried.VersionCount != 2 || retried.CurrentVersion != 2 {
		t.Fatalf("a retried save made a version: %+v", retried)
	}
	racing := uploadArtifactContent(t, ana, space, []byte("two, written elsewhere"))
	for _, version := range []int{2, 5} {
		said := ana.Do(http.MethodPost, versions, map[string]any{"upload_id": racing, "version": version}).Want(http.StatusConflict).Map()
		if said["code"] != "version_conflict" || said["last_version"] != float64(2) {
			t.Fatalf("a save at version %d answered %v", version, said)
		}
	}
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": racing}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, versions, map[string]any{"upload_id": racing, "version": 1}).Want(http.StatusBadRequest)
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, []byte("two")) {
		t.Fatalf("a refused save changed the content: %q", got)
	}
}

func TestAnArtifactTakesAPlainNameTypeAndPath(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/artifacts"
	upload := uploadArtifactContent(t, ana, space, []byte("MSA1"))
	for name, change := range map[string]func(map[string]any){
		"no name":            func(body map[string]any) { delete(body, "name") },
		"a folder in a name": func(body map[string]any) { body["name"] = "notes/plan.md" },
		"a dot name":         func(body map[string]any) { body["name"] = ".." },
		"a bad type":         func(body map[string]any) { body["mime"] = "not a type" },
		"a long path":        func(body map[string]any) { body["path"] = strings.Repeat("p", 4097) },
		"a sealed meta":      func(body map[string]any) { body["meta"] = []byte("MSD1 sealed name") },
	} {
		body := newArtifactBody(t, ana, space, "plan.md", upload)
		change(body)
		if code := ana.Do(http.MethodPost, base, body).Code; code != http.StatusBadRequest {
			t.Fatalf("a create with %s = %d", name, code)
		}
	}
	var page struct {
		Artifacts []artifact `json:"artifacts"`
	}
	ana.Do(http.MethodGet, base, nil).Want(http.StatusOK).Decode(&page)
	if len(page.Artifacts) != 0 {
		t.Fatalf("refused creates left artifacts: %+v", page.Artifacts)
	}
	body := newArtifactBody(t, ana, space, "cafe\u0301.md", upload)
	body["mime"], body["path"] = "Text/Markdown; charset=utf-8", "notes"
	var created artifact
	ana.Do(http.MethodPost, base, body).Want(http.StatusCreated).Decode(&created)
	if created.Name != "café.md" || created.MIME != "text/markdown" || created.Path != "notes" || created.Size != 4 {
		t.Fatalf("created %+v", created)
	}
	ana.Do(http.MethodPatch, base+"/"+created.ID, map[string]any{}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, base+"/"+created.ID, map[string]any{"name": "a/b"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPatch, base+"/"+created.ID, map[string]any{"meta": []byte("MSD1")}).Want(http.StatusBadRequest)
	if read := readArtifact(ana, space, created.ID); read.VersionCount != 1 || read.Name != "café.md" {
		t.Fatalf("refused writes changed the artifact: %+v", read)
	}
}

func TestRestoringAVersionMakesItCurrentAndKeepsTheRest(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "logo.svg", []byte("<svg>one</svg>"))
	addVersion(t, ana, space, created.ID, []byte("<svg>two</svg>"))
	base := "/v1/spaces/" + space + "/artifacts/" + created.ID
	var restored artifact
	ana.Do(http.MethodPost, base+"/versions/1/restore", nil).Want(http.StatusOK).Decode(&restored)
	if restored.CurrentVersion != 1 || restored.LastVersion != 2 || restored.VersionCount != 2 {
		t.Fatalf("restored %+v", restored)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, []byte("<svg>one</svg>")) {
		t.Fatalf("after restore %q", got)
	}
	ana.Do(http.MethodPost, base+"/versions/1/restore", nil).Want(http.StatusOK)
	ana.Do(http.MethodPost, base+"/versions/7/restore", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, base+"/versions/x/restore", nil).Want(http.StatusBadRequest)
	if next := addVersion(t, ana, space, created.ID, []byte("<svg>three</svg>")); next.CurrentVersion != 3 {
		t.Fatalf("a save after a restore %+v", next)
	}
}

func TestDeletingVersionsKeepsTheCurrentOne(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "song.txt", []byte("verse"))
	addVersion(t, ana, space, created.ID, []byte("verse and chorus"))
	addVersion(t, ana, space, created.ID, []byte("verse, chorus and bridge"))
	base := "/v1/spaces/" + space + "/artifacts/" + created.ID
	ana.Do(http.MethodDelete, base+"/versions/3", nil).Want(http.StatusConflict)
	ana.Do(http.MethodDelete, base+"/versions/1", nil).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, base+"/content?version=1", nil).Want(http.StatusNotFound)
	var cleared artifact
	ana.Do(http.MethodPost, base+"/versions/clear", nil).Want(http.StatusOK).Decode(&cleared)
	if cleared.VersionCount != 1 || cleared.CurrentVersion != 3 {
		t.Fatalf("cleared %+v", cleared)
	}
	ana.Do(http.MethodPost, base+"/versions/clear", nil).Want(http.StatusOK)
	if got := artifactBytes(t, ana, space, created.ID, ""); !bytes.Equal(got, []byte("verse, chorus and bridge")) {
		t.Fatalf("after clearing %q", got)
	}
}

func TestRenamingMovingAndDeletingAnArtifact(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "draft.txt", []byte("words"))
	base := "/v1/spaces/" + space + "/artifacts/" + created.ID
	var changed artifact
	ana.Do(http.MethodPatch, base, map[string]string{"name": "final.txt", "path": "done"}).Want(http.StatusOK).Decode(&changed)
	if changed.Name != "final.txt" || changed.Path != "done" || changed.MIME != "text/plain" || changed.CurrentVersion != 1 {
		t.Fatalf("changed %+v", changed)
	}
	var moved artifact
	ana.Do(http.MethodPatch, base, map[string]string{"path": ""}).Want(http.StatusOK).Decode(&moved)
	if moved.Name != "final.txt" || moved.Path != "" {
		t.Fatalf("moved %+v", moved)
	}
	ana.Do(http.MethodDelete, base, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, base, nil).Want(http.StatusNotFound)
	ana.Do(http.MethodGet, base+"/versions", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodDelete, base, nil).Want(http.StatusNotFound)
}
