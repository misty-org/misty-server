package storage

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func openDirect(t *testing.T, ana, ben *apitest.Person) string {
	t.Helper()
	ana.Do(http.MethodPost, "/v1/friends/requests", map[string]string{"username": ben.Username}).Want(http.StatusAccepted)
	ben.Do(http.MethodPost, "/v1/friends/requests/"+ana.ID+"/accept", nil).Want(http.StatusNoContent)
	var direct struct {
		ID string `json:"id"`
	}
	ana.Do(http.MethodPost, "/v1/dms", map[string]string{"user_id": ben.ID}).Want(http.StatusOK).Decode(&direct)
	if direct.ID == "" {
		t.Fatal("the direct message has no id")
	}
	return direct.ID
}

func TestAFileSentInADirectMessageReachesOnlyItsPeople(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	dm := openDirect(t, ana, ben)
	base := "/v1/dms/" + dm + "/attachments"
	content := []byte("just between us")
	attachmentID := attach(t, ana, base, "us.txt", content)
	download := base + "/" + attachmentID + "/download"
	if got := fetchDownload(t, ana, download); string(got) != string(content) {
		t.Fatalf("the sender read %q", got)
	}
	sendMessage(ana, dm, attachmentID).Want(http.StatusCreated)
	if got := fetchDownload(t, ben, download); string(got) != string(content) {
		t.Fatalf("the other person read %q", got)
	}
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, download, nil},
		{http.MethodPost, base + "/uploads", attachmentBody("x.txt", "text/plain", content)},
		{http.MethodPost, base + "/uploads/upload_x/finalize", nil},
		{http.MethodPost, base + "/uploads/upload_x/abort", nil},
	} {
		if code := eve.Do(request.method, request.path, request.body).Code; code != http.StatusForbidden && code != http.StatusNotFound {
			t.Errorf("%s %s by someone outside = %d", request.method, request.path, code)
		}
	}
	ana.Do(http.MethodGet, "/v1/spaces/"+dm+"/attachments/"+attachmentID+"/download", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, "/v1/spaces/"+dm+"/library/uploads", attachmentBody("y.txt", "text/plain", content)).Want(http.StatusNotFound)
}

func TestAnAbortedDirectUploadIsGone(t *testing.T) {
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	dm := openDirect(t, ana, ben)
	base := "/v1/dms/" + dm + "/attachments/uploads"
	content := []byte("second thoughts")
	started := startUpload(ana, base, attachmentBody("thoughts.txt", "text/plain", content))
	ana.Do(http.MethodPost, base+"/"+started.Upload.ID+"/abort", nil, started.token()).Want(http.StatusNoContent)
	ana.Do(http.MethodPost, base+"/"+started.Upload.ID+"/finalize", nil, started.token()).Want(http.StatusConflict)
}
