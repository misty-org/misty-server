package storage

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAMemberSavesAnArtifactAndReadsItBack(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("first draft of the launch plan")
	created := createArtifact(t, ana, space, "plan.md", "text/markdown", content)
	if created.CurrentVersion != 1 || created.VersionCount != 1 || created.Size != int64(len(content)) || created.CreatedBy != ana.ID {
		t.Fatalf("created %+v", created)
	}
	var read artifact
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID, nil).Want(http.StatusOK).Decode(&read)
	if read.Name != "plan.md" || read.MIME != "text/markdown" {
		t.Fatalf("read %+v", read)
	}
	var page struct {
		Artifacts []artifact `json:"artifacts"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts?limit=10", nil).Want(http.StatusOK).Decode(&page)
	if len(page.Artifacts) != 1 || page.Artifacts[0].ID != created.ID {
		t.Fatalf("listed %+v", page.Artifacts)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); string(got) != string(content) {
		t.Fatalf("content %q", got)
	}
}

func TestCreatingAnArtifactAgainWithTheSameIDReturnsTheFirstOne(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	content := []byte("only once")
	uploadID := uploadArtifactContent(t, ana, space, content)
	body := map[string]string{"id": newArtifactID(), "name": "once.txt", "mime": "text/plain", "upload_id": uploadID}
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
	created := createArtifact(t, ana, space, "report.txt", "text/plain", []byte("version one"))
	second := addVersion(t, ana, space, created.ID, []byte("version two"))
	third := addVersion(t, ana, space, created.ID, []byte("version three"))
	if second.CurrentVersion != 2 || third.CurrentVersion != 3 || third.VersionCount != 3 {
		t.Fatalf("second %+v third %+v", second, third)
	}
	var listed struct {
		Versions []struct {
			Version int64  `json:"version"`
			SHA256  string `json:"sha256"`
		} `json:"versions"`
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/versions", nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Versions) != 3 {
		t.Fatalf("versions %+v", listed.Versions)
	}
	if got := artifactBytes(t, ana, space, created.ID, "?version=1"); string(got) != "version one" {
		t.Fatalf("version 1 reads %q", got)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); string(got) != "version three" {
		t.Fatalf("current reads %q", got)
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/content?version=0", nil).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/artifacts/"+created.ID+"/content?version=9", nil).Want(http.StatusNotFound)
}

func TestRestoringAVersionMakesItCurrentAndKeepsTheRest(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "logo.svg", "image/svg+xml", []byte("<svg>one</svg>"))
	addVersion(t, ana, space, created.ID, []byte("<svg>two</svg>"))
	base := "/v1/spaces/" + space + "/artifacts/" + created.ID
	var restored artifact
	ana.Do(http.MethodPost, base+"/versions/1/restore", nil, device()).Want(http.StatusOK).Decode(&restored)
	if restored.CurrentVersion != 1 || restored.VersionCount != 2 {
		t.Fatalf("restored %+v", restored)
	}
	if got := artifactBytes(t, ana, space, created.ID, ""); string(got) != "<svg>one</svg>" {
		t.Fatalf("after restore %q", got)
	}
	ana.Do(http.MethodPost, base+"/versions/1/restore", nil, device()).Want(http.StatusOK)
	ana.Do(http.MethodPost, base+"/versions/7/restore", nil, device()).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, base+"/versions/x/restore", nil, device()).Want(http.StatusBadRequest)
}

func TestDeletingVersionsKeepsTheCurrentOne(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "song.txt", "text/plain", []byte("verse"))
	addVersion(t, ana, space, created.ID, []byte("verse and chorus"))
	addVersion(t, ana, space, created.ID, []byte("verse, chorus and bridge"))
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
	if got := artifactBytes(t, ana, space, created.ID, ""); string(got) != "verse, chorus and bridge" {
		t.Fatalf("after clearing %q", got)
	}
}

func TestRenamingAndDeletingAnArtifact(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	created := createArtifact(t, ana, space, "draft.txt", "text/plain", []byte("words"))
	base := "/v1/spaces/" + space + "/artifacts/" + created.ID
	var renamed artifact
	ana.Do(http.MethodPatch, base, map[string]string{"name": "final.txt"}, device()).Want(http.StatusOK).Decode(&renamed)
	if renamed.Name != "final.txt" {
		t.Fatalf("renamed %+v", renamed)
	}
	ana.Do(http.MethodPatch, base, map[string]string{"name": "final.txt"}, device()).Want(http.StatusOK)
	ana.Do(http.MethodDelete, base, nil, device()).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, base, nil).Want(http.StatusNotFound)
	ana.Do(http.MethodGet, base+"/versions", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodDelete, base, nil, device()).Want(http.StatusNotFound)
}
