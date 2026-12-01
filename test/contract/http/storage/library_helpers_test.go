package storage

import (
	"net/http"
	"testing"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type libraryUpload struct {
	Upload struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"upload"`
	Transfer struct {
		URL    string `json:"url"`
		Method string `json:"method"`
	} `json:"transfer"`
	Finalize struct {
		Headers map[string]string `json:"headers"`
	} `json:"finalize"`
}

func (u libraryUpload) token() apitest.Header {
	return apitest.Header{api.LibraryUploadTokenHeader: u.Finalize.Headers[api.LibraryUploadTokenHeader]}
}

type finalized struct {
	Upload struct {
		State string `json:"state"`
	} `json:"upload"`
	Attachment *struct {
		ID string `json:"id"`
	} `json:"attachment"`
	NoteAsset *struct {
		ID     string `json:"id"`
		NoteID string `json:"note_id"`
	} `json:"note_asset"`
}

type download struct {
	URL      string `json:"url"`
	Filename string `json:"filename"`
	MIMEType string `json:"mime_type"`
	ByteSize int64  `json:"byte_size"`
	SHA256   string `json:"sha256"`
}

func attachmentBody(name, mime string, content []byte) map[string]any {
	return map[string]any{"filename": name, "mime_type": mime, "byte_size": len(content),
		"sha256": digest(content), "purpose": "attachment"}
}

func startUpload(p *apitest.Person, path string, body map[string]any) libraryUpload {
	var started libraryUpload
	p.Do(http.MethodPost, path, body).Want(http.StatusCreated).Decode(&started)
	return started
}

func attach(t *testing.T, p *apitest.Person, base string, name string, content []byte) string {
	t.Helper()
	started := startUpload(p, base+"/uploads", attachmentBody(name, "text/plain", content))
	p.Do(http.MethodPut, pathOf(t, started.Transfer.URL), content).Want(http.StatusOK)
	var done finalized
	p.Do(http.MethodPost, base+"/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).
		Want(http.StatusOK).Decode(&done)
	if done.Attachment == nil || done.Attachment.ID == "" || done.Upload.State != "ready" {
		t.Fatalf("finalized %+v", done)
	}
	return done.Attachment.ID
}

func fetchDownload(t *testing.T, p *apitest.Person, path string) []byte {
	t.Helper()
	var signed download
	response := p.Do(http.MethodGet, path, nil).Want(http.StatusOK)
	response.Decode(&signed)
	if response.Header().Get(api.LibrarySignedDownloadHeader) != "1" {
		t.Fatalf("the download is not marked signed: %v", response.Header())
	}
	return p.Do(http.MethodGet, pathOf(t, signed.URL), nil).Want(http.StatusOK).Body.Bytes()
}

func sendMessage(p *apitest.Person, spaceID string, attachments ...string) apitest.Response {
	return p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/messages", map[string]any{
		"content":        []map[string]string{{"type": "text", "text": "see attached"}},
		"attachment_ids": attachments,
	})
}
