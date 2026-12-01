package storage

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func pngBytes() []byte {
	return []byte("\x89PNG\r\n\x1a\nnot really a picture but close enough")
}

func newNote(p *apitest.Person, spaceID, title string) string {
	var note struct {
		ID string `json:"id"`
	}
	p.Do(http.MethodPost, "/v1/spaces/"+spaceID+"/notes", map[string]string{"title": title}).
		Want(http.StatusCreated).Decode(&note)
	return note.ID
}

func noteAssetBody(name, mime string, content []byte) map[string]any {
	return map[string]any{"filename": name, "mime_type": mime, "byte_size": len(content), "sha256": digest(content)}
}

func TestAPictureInANoteUploadsListsDownloadsAndGoes(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	note := newNote(ana, space, "Moodboard")
	base := "/v1/spaces/" + space + "/notes/" + note + "/assets"
	content := pngBytes()
	started := startUpload(ana, base+"/uploads", noteAssetBody("sky.png", "image/png", content))
	ana.Do(http.MethodPut, pathOf(t, started.Transfer.URL), content).Want(http.StatusOK)
	var done finalized
	ana.Do(http.MethodPost, base+"/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).
		Want(http.StatusOK).Decode(&done)
	if done.NoteAsset == nil || done.NoteAsset.NoteID != note {
		t.Fatalf("finalized %+v", done)
	}
	var listed struct {
		Assets []struct {
			ID string `json:"id"`
		} `json:"assets"`
	}
	ana.Do(http.MethodGet, base, nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Assets) != 1 || listed.Assets[0].ID != done.NoteAsset.ID {
		t.Fatalf("listed %+v", listed.Assets)
	}
	asset := base + "/" + done.NoteAsset.ID
	var signed download
	ana.Do(http.MethodGet, asset+"/download", nil).Want(http.StatusOK).Decode(&signed)
	if signed.MIMEType != "image/png" || signed.ByteSize != int64(len(content)) || signed.SHA256 != digest(content) {
		t.Fatalf("download descriptor %+v", signed)
	}
	if got := ana.Do(http.MethodGet, pathOf(t, signed.URL), nil).Want(http.StatusOK).Body.String(); got != string(content) {
		t.Fatalf("downloaded %q", got)
	}
	s.Anonymous().Do(http.MethodGet, asset+"/download", nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodDelete, asset, nil).Want(http.StatusUnauthorized)
	ana.Do(http.MethodDelete, asset, nil).Want(http.StatusNoContent)
	ana.Do(http.MethodGet, asset+"/download", nil).Want(http.StatusNotFound)
}

func TestANoteTakesOnlyPicturesOfAllowedSize(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	note := newNote(ana, space, "Moodboard")
	uploads := "/v1/spaces/" + space + "/notes/" + note + "/assets/uploads"
	content := pngBytes()
	ana.Do(http.MethodPost, uploads, noteAssetBody("script.js", "text/javascript", content)).Want(http.StatusBadRequest)
	big := noteAssetBody("huge.png", "image/png", content)
	big["byte_size"] = 16 << 20
	ana.Do(http.MethodPost, uploads, big).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, uploads, map[string]any{"filename": "x.png", "mime_type": "image/png", "byte_size": 3, "sha256": "zz"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, uploads, "{").Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodPost, uploads, noteAssetBody("a.png", "image/png", content)).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodGet, "/v1/spaces/"+space+"/notes/"+note+"/assets", nil).Want(http.StatusUnauthorized)
}

func TestAStrangerCannotTouchAnotherSpacesNotePictures(t *testing.T) {
	s := apitest.Start(t)
	ana, eve := s.Person("ana"), s.Person("eve")
	space := ana.Space("Studio")
	note := newNote(ana, space, "Moodboard")
	base := "/v1/spaces/" + space + "/notes/" + note + "/assets"
	content := pngBytes()
	started := startUpload(ana, base+"/uploads", noteAssetBody("sky.png", "image/png", content))
	ana.Do(http.MethodPut, pathOf(t, started.Transfer.URL), content).Want(http.StatusOK)
	var done finalized
	ana.Do(http.MethodPost, base+"/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).
		Want(http.StatusOK).Decode(&done)
	asset := base + "/" + done.NoteAsset.ID
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, base},
		{http.MethodGet, asset + "/download"},
		{http.MethodDelete, asset},
	} {
		if code := eve.Do(request.method, request.path, nil).Code; code < 400 {
			t.Errorf("%s %s by a stranger = %d", request.method, request.path, code)
		}
	}
	if code := eve.Do(http.MethodPost, base+"/uploads", noteAssetBody("mine.png", "image/png", content)).Code; code < 400 {
		t.Errorf("a stranger started a picture upload: %d", code)
	}
	ana.Do(http.MethodGet, asset+"/download", nil).Want(http.StatusOK)
}

func TestANotePictureFinalizesOnlyUnderItsOwnNote(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Studio")
	note, other := newNote(ana, space, "Moodboard"), newNote(ana, space, "Elsewhere")
	content := pngBytes()
	started := startUpload(ana, "/v1/spaces/"+space+"/notes/"+note+"/assets/uploads", noteAssetBody("sky.png", "image/png", content))
	ana.Do(http.MethodPut, pathOf(t, started.Transfer.URL), content).Want(http.StatusOK)
	if code := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/notes/"+other+"/assets/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).Code; code < 400 || code >= 500 {
		t.Fatalf("finalizing under another note = %d", code)
	}
	if code := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/library/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).Code; code < 400 || code >= 500 {
		t.Fatalf("finalizing a note picture as a chat attachment = %d", code)
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/notes/"+note+"/assets/uploads/"+started.Upload.ID+"/finalize", nil, started.token()).
		Want(http.StatusOK)
}
