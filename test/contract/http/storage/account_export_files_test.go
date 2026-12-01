package storage

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAnAccountExportAsksForThePasswordAndLinksThePersonsFiles(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	content := []byte("ana's field notes")
	attachmentID := attach(t, ana, "/v1/spaces/"+space+"/library", "notes.txt", content)
	sendMessage(ana, space, attachmentID).Want(http.StatusCreated)
	theirs := attach(t, ben, "/v1/spaces/"+space+"/library", "ben.txt", []byte("ben's own file"))
	sendMessage(ben, space, theirs).Want(http.StatusCreated)

	ana.Do(http.MethodPost, "/v1/me/export", map[string]string{"password": "not the password"}).Want(http.StatusUnauthorized)

	var manifest struct {
		Assets []struct {
			ID       string   `json:"id"`
			Download download `json:"download"`
		} `json:"assets"`
	}
	response := ana.Do(http.MethodPost, "/v1/me/export", map[string]string{"password": apitest.Password}).Want(http.StatusOK)
	response.Decode(&manifest)
	if len(manifest.Assets) != 1 || manifest.Assets[0].ID != attachmentID {
		t.Fatalf("the export lists %+v, want only ana's attachment %s", manifest.Assets, attachmentID)
	}
	link := manifest.Assets[0].Download
	if link.ByteSize != int64(len(content)) || link.SHA256 != digest(content) || link.URL == "" {
		t.Fatalf("the export's link is %+v", link)
	}
	if got := ana.Do(http.MethodGet, pathOf(t, link.URL), nil).Want(http.StatusOK).Body.String(); got != string(content) {
		t.Fatalf("the export's link served %q", got)
	}
}
