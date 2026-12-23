package storage

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestAReportKeepsTheFileOfADeletedMessageUntilTheReportIsPurged(t *testing.T) {
	t.Setenv("MISTY_OPERATOR_TOKEN", "operator-secret-for-report-files")
	s := apitest.Start(t)
	operator := s.Anonymous()
	operator.Bearer = "operator-secret-for-report-files"
	ana, ben, cat := s.Person("ana"), s.Person("ben"), s.Person("cat")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	ana.Invite(space, cat)
	base := "/v1/spaces/" + space
	content := []byte("an awful file " + space)
	started := startUpload(ben, base+"/library/uploads", attachmentBody("awful.txt", "text/plain", content))
	target := pathOf(t, started.Transfer.URL)
	ben.Do(http.MethodPut, target, content).Want(http.StatusOK)
	var done finalized
	ben.Do(http.MethodPost, base+"/library/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).Want(http.StatusOK).Decode(&done)
	key := s.Blobs.KeyOf(target)
	s.Blobs.Plant(key, content, time.Now().Add(-48*time.Hour))
	var sent struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	sendMessage(ben, space, done.Attachment.ID).Want(http.StatusCreated).Decode(&sent)

	var filed struct {
		Report struct {
			ID string `json:"id"`
		} `json:"report"`
	}
	cat.Do(http.MethodPost, base+"/reports", map[string]string{"message_id": sent.Message.ID, "reason": "sexual"}).Want(http.StatusCreated).Decode(&filed)
	ben.Do(http.MethodDelete, base+"/messages/"+sent.Message.ID, nil).Want(http.StatusNoContent)
	reconcile := func() {
		t.Helper()
		if _, err := s.Library.ReconcileLibraryObjects(context.Background(), time.Hour, 1000); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()

	var listed struct {
		Reports []struct {
			Files []struct {
				ID          string `json:"id"`
				DisplayName string `json:"display_name"`
				MIMEType    string `json:"mime_type"`
			} `json:"files"`
		} `json:"reports"`
	}
	ana.Do(http.MethodGet, base+"/reports", nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Reports) != 1 || len(listed.Reports[0].Files) != 1 || listed.Reports[0].Files[0].DisplayName != "awful.txt" || listed.Reports[0].Files[0].MIMEType != "text/plain" {
		t.Fatalf("listed %+v", listed)
	}
	file := "/reports/" + filed.Report.ID + "/files/" + listed.Reports[0].Files[0].ID
	if got := fetchDownload(t, ana, base+file); string(got) != string(content) {
		t.Fatalf("the admin read %q", got)
	}
	if got := fetchDownload(t, operator, "/operator/v1"+file); string(got) != string(content) {
		t.Fatalf("the operator read %q", got)
	}
	cat.Do(http.MethodGet, base+file, nil).Want(http.StatusForbidden)
	ana.Do(http.MethodGet, "/operator/v1"+file, nil).Want(http.StatusUnauthorized)
	ana.Do(http.MethodGet, base+"/reports/"+filed.Report.ID+"/files/nope", nil).Want(http.StatusNotFound)

	ana.Do(http.MethodPatch, base+"/reports/"+filed.Report.ID, map[string]string{"status": "actioned"}).Want(http.StatusOK)
	if _, err := s.Database.Conn.Exec(`UPDATE space_reports SET settled_at=now()-interval '91 days' WHERE id=$1`, filed.Report.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Database.PurgeExpiredReports(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if s.Blobs.Has(key) {
		t.Fatal("the file outlived its report")
	}
	ana.Do(http.MethodGet, base+file, nil).Want(http.StatusNotFound)
}
