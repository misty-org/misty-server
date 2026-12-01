package storage

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func TestDownloadsStopAtTheDailyLimitForEachPerson(t *testing.T) {
	t.Setenv("MISTY_EGRESS_MAX_BYTES_PER_IDENTITY_DAY", "30")
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	content := []byte("twenty bytes exactly")
	attachmentID := attach(t, ana, "/v1/spaces/"+space+"/library", "twenty.txt", content)
	sendMessage(ana, space, attachmentID).Want(http.StatusCreated)
	download := "/v1/spaces/" + space + "/attachments/" + attachmentID + "/download"
	ana.Do(http.MethodGet, download, nil).Want(http.StatusOK)
	ana.Do(http.MethodGet, download, nil).Want(http.StatusOK)
	refused := ana.Do(http.MethodGet, download, nil).Want(http.StatusTooManyRequests)
	if refused.Header().Get("Retry-After") == "" {
		t.Fatalf("the refusal has no Retry-After: %v", refused.Header())
	}
	ben.Do(http.MethodGet, download, nil).Want(http.StatusOK)

	note := newNote(ana, space, "Moodboard")
	picture := pngBytes()
	started := startUpload(ana, "/v1/spaces/"+space+"/notes/"+note+"/assets/uploads", noteAssetBody("sky.png", "image/png", picture))
	ana.Do(http.MethodPut, pathOf(t, started.Transfer.URL), picture).Want(http.StatusOK)
	var done finalized
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/notes/"+note+"/assets/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).
		Want(http.StatusOK).Decode(&done)
	ana.Do(http.MethodGet, "/v1/spaces/"+space+"/notes/"+note+"/assets/"+done.NoteAsset.ID+"/download", nil).Want(http.StatusTooManyRequests)
}

func TestDownloadsStopForEveryoneAtTheServersDailyLimit(t *testing.T) {
	t.Setenv("MISTY_EGRESS_MAX_BYTES_PER_DAY", "30")
	s := apitest.Start(t)
	ana, ben := s.Person("ana"), s.Person("ben")
	space := ana.Space("Studio")
	ana.Invite(space, ben)
	attachmentID := attach(t, ana, "/v1/spaces/"+space+"/library", "forty.txt", []byte("forty bytes of content, more or less ok"))
	sendMessage(ana, space, attachmentID).Want(http.StatusCreated)
	download := "/v1/spaces/" + space + "/attachments/" + attachmentID + "/download"
	ana.Do(http.MethodGet, download, nil).Want(http.StatusOK)
	ben.Do(http.MethodGet, download, nil).Want(http.StatusTooManyRequests)
}

func TestReconciliationFindsOrphanedMissingAndChangedObjects(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	base := "/v1/spaces/" + space + "/library"
	keyOf := func(name string, content []byte) string {
		started := startUpload(ana, base+"/uploads", attachmentBody(name, "text/plain", content))
		target := pathOf(t, started.Transfer.URL)
		ana.Do(http.MethodPut, target, content).Want(http.StatusOK)
		ana.Do(http.MethodPost, base+"/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).Want(http.StatusOK)
		return grantOf(t, target).Key
	}
	removeStoredObject(t, keyOf("lost.txt", []byte("this one goes missing")))
	corruptStoredObject(t, keyOf("changed.txt", []byte("this one changes")), []byte("changed beyond recognition"))
	keyOf("fine.txt", []byte("this one is fine"))
	orphan := filepath.Join(os.Getenv("MISTY_BLOB_DIR"), "library", "0123456789abcdef0123456789abcdef")
	if err := os.WriteFile(orphan, []byte("nobody's"), 0o600); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{"size": 8, "sha256": digest([]byte("nobody's"))})
	if err := os.WriteFile(orphan+".meta", meta, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}
	report, err := s.Library.ReconcileLibraryObjects(context.Background(), time.Hour, 250)
	if err != nil {
		t.Fatal(err)
	}
	if report.OrphanObjectsDeleted != 1 || report.MissingPermanentObjects < 1 || report.MismatchedObjects < 1 || report.InventoryObjectsChecked != 3 {
		t.Fatalf("report %+v", report)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("the orphan is still there: %v", err)
	}
	if _, err := s.Library.ReconcileLibraryObjects(context.Background(), 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Library.CleanupExpiredJournalAssets(context.Background(), time.Hour, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.LibraryStore.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAnUnchangedListAnswersNotModified(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Space("Studio")
	first := ana.Do(http.MethodGet, "/v1/spaces", nil).Want(http.StatusOK)
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("no ETag: %v", first.Header())
	}
	ana.Do(http.MethodGet, "/v1/spaces", nil, apitest.Header{"If-None-Match": etag}).Want(http.StatusNotModified)
	ana.Do(http.MethodGet, "/v1/spaces", nil, apitest.Header{"If-None-Match": `W/"other", ` + etag}).Want(http.StatusNotModified)
	ana.Do(http.MethodGet, "/v1/spaces", nil, apitest.Header{"If-None-Match": `"different"`}).Want(http.StatusOK)
	ana.Space("Second")
	ana.Do(http.MethodGet, "/v1/spaces", nil, apitest.Header{"If-None-Match": etag}).Want(http.StatusOK)
	s.Anonymous().Do(http.MethodGet, "/v1/spaces", nil).Want(http.StatusUnauthorized)
}
