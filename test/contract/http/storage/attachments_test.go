package storage

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAnAttachmentGoesFromUploadToMessageToDownload(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	content := []byte("minutes of the meeting")
	attachmentID := attach(t, ana, "/v1/spaces/"+space+"/library", "minutes.txt", content)
	download := "/v1/spaces/" + space + "/attachments/" + attachmentID + "/download"
	if got := fetchDownload(t, ana, download); string(got) != string(content) {
		t.Fatalf("the uploader read %q", got)
	}
	sendMessage(ana, space, attachmentID).Want(http.StatusCreated)
	if got := fetchDownload(t, ben, download); string(got) != string(content) {
		t.Fatalf("a member read %q", got)
	}
	if code := eve.Do(http.MethodGet, download, nil).Code; code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("a stranger downloaded an attachment: %d", code)
	}
	s.Anonymous().Do(http.MethodGet, download, nil).Want(http.StatusUnauthorized)
}

func TestFinalizingAnUploadNeedsItsTokenAndItsBytes(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/library/uploads"
	content := []byte("the real bytes")
	started := startUpload(ana, base, attachmentBody("real.txt", "text/plain", content))
	finalize := base + "/" + started.Upload.ID + "/finalize"
	ana.Do(http.MethodPost, finalize, nil, apitest.Header{"X-Misty-Library-Upload-Token": "guess"}).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, finalize, nil).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, finalize, nil, started.token()).Want(http.StatusUnprocessableEntity)
	ana.Do(http.MethodPost, finalize, nil, started.token()).Want(http.StatusConflict)
	ana.Do(http.MethodPost, base+"/"+started.Upload.ID+"/abort", nil, started.token()).Want(http.StatusNoContent)

	again := startUpload(ana, base, attachmentBody("real.txt", "text/plain", content))
	ana.Do(http.MethodPut, pathOf(t, again.Transfer.URL), content).Want(http.StatusOK)
	var first, second finalized
	ana.Do(http.MethodPost, base+"/"+again.Upload.ID+"/finalize", nil, again.token()).Want(http.StatusOK).Decode(&first)
	ana.Do(http.MethodPost, base+"/"+again.Upload.ID+"/finalize", nil, again.token()).Want(http.StatusOK).Decode(&second)
	if first.Attachment == nil || second.Attachment == nil || first.Attachment.ID != second.Attachment.ID {
		t.Fatalf("finalizing twice gave %+v then %+v", first, second)
	}
}

func TestACorruptedUploadIsRejectedAtFinalize(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/library/uploads"
	content := []byte("bytes that will rot")
	started := startUpload(ana, base, attachmentBody("rot.txt", "text/plain", content))
	target := pathOf(t, started.Transfer.URL)
	ana.Do(http.MethodPut, target, content).Want(http.StatusOK)
	corruptStoredObject(t, grantOf(t, target).Key, []byte("rotten"))
	ana.Do(http.MethodPost, base+"/"+started.Upload.ID+"/finalize", nil, started.token()).Want(http.StatusUnprocessableEntity)
}

func TestTheSameFileUploadedTwiceIsKeptOnce(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/library"
	content := []byte("a file worth sharing twice")
	first := startUpload(ana, base+"/uploads", attachmentBody("one.txt", "text/plain", content))
	ana.Do(http.MethodPut, pathOf(t, first.Transfer.URL), content).Want(http.StatusOK)
	ana.Do(http.MethodPost, base+"/uploads/"+first.Upload.ID+"/finalize", nil, first.token()).Want(http.StatusOK)
	secondID := attach(t, ana, base, "two.txt", content)
	removeStoredObject(t, grantOf(t, pathOf(t, first.Transfer.URL)).Key)
	thirdID := attach(t, ana, base, "three.txt", content)
	for _, id := range []string{secondID, thirdID} {
		if got := fetchDownload(t, ana, "/v1/spaces/"+space+"/attachments/"+id+"/download"); string(got) != string(content) {
			t.Fatalf("attachment %s reads %q", id, got)
		}
	}
}

func TestAbortingAnUploadLetsItGo(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/library"
	content := []byte("changed my mind")
	started := startUpload(ana, base+"/uploads", attachmentBody("maybe.txt", "text/plain", content))
	ana.Do(http.MethodPut, pathOf(t, started.Transfer.URL), content).Want(http.StatusOK)
	abort := base + "/uploads/" + started.Upload.ID + "/abort"
	ana.Do(http.MethodPost, abort, nil, started.token()).Want(http.StatusNoContent)
	ana.Do(http.MethodPost, abort, nil, started.token()).Want(http.StatusNoContent)
	ana.Do(http.MethodPost, base+"/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).Want(http.StatusConflict)

	ready := startUpload(ana, base+"/uploads", attachmentBody("unsent.txt", "text/plain", []byte("never sent")))
	ana.Do(http.MethodPut, pathOf(t, ready.Transfer.URL), []byte("never sent")).Want(http.StatusOK)
	var done finalized
	ana.Do(http.MethodPost, base+"/uploads/"+ready.Upload.ID+"/finalize", nil, ready.token()).Want(http.StatusOK).Decode(&done)
	ana.Do(http.MethodPost, base+"/uploads/"+ready.Upload.ID+"/abort", nil, ready.token()).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/attachments/"+done.Attachment.ID+"/download", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, base+"/uploads/upload_missing/abort", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, base+"/uploads/upload_missing/finalize", nil).Want(http.StatusNotFound)
	other := startUpload(ana, base+"/uploads", attachmentBody("other.txt", "text/plain", content))
	ana.Do(http.MethodPost, base+"/uploads/"+other.Upload.ID+"/abort", nil, apitest.Header{"X-Misty-Library-Upload-Token": "guess"}).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, base+"/uploads/"+other.Upload.ID+"/abort", nil, other.token()).Want(http.StatusNoContent)
}

func TestUploadRequestsAreCheckedFirst(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/library/uploads"
	content := []byte("checked")
	good := attachmentBody("ok.txt", "text/plain", content)
	s.Anonymous().Do(http.MethodPost, base, good).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, base, good, apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)
	if code := eve.Do(http.MethodPost, base, good).Code; code < 400 {
		t.Fatalf("a stranger started an upload in someone else's Space: %d", code)
	}
	for _, change := range []func(map[string]any){
		func(b map[string]any) { b["byte_size"] = 0 },
		func(b map[string]any) { b["byte_size"] = 11 << 20 },
		func(b map[string]any) { b["sha256"] = "abc" },
	} {
		body := attachmentBody("ok.txt", "text/plain", content)
		change(body)
		ana.Do(http.MethodPost, base, body).Want(http.StatusBadRequest)
	}
	for _, purpose := range []string{"note_attachment", "artifact", "unknown"} {
		body := attachmentBody("ok.txt", "text/plain", content)
		body["purpose"] = purpose
		ana.Do(http.MethodPost, base, body).Want(http.StatusServiceUnavailable)
	}
	ana.Do(http.MethodPost, base, "{").Want(http.StatusBadRequest)
}

func TestStorageUsageShowsItsNumbersOnlyToTheOwner(t *testing.T) {
	s := apitest.Start(t)
	ana, ben, eve := s.Person("ana"), s.Person("ben"), s.Person("eve")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	attach(t, ana, "/v1/spaces/"+space+"/library", "usage.txt", []byte("counted"))
	usage := "/v1/spaces/" + space + "/library/usage"
	owner := ana.Do(http.MethodGet, usage, nil).Want(http.StatusOK).Map()
	if _, ok := owner["owner_user_id"]; !ok {
		t.Fatalf("the owner sees %v", owner)
	}
	member := ben.Do(http.MethodGet, usage, nil).Want(http.StatusOK).Map()
	if len(member) != 2 || member["storage_available"] != true {
		t.Fatalf("a member sees %v", member)
	}
	if code := eve.Do(http.MethodGet, usage, nil).Code; code < 400 {
		t.Fatalf("a stranger read storage usage: %d", code)
	}
	s.Anonymous().Do(http.MethodGet, usage, nil).Want(http.StatusUnauthorized)
}
