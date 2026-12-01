package storage

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	api "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type partsStore struct {
	mu        sync.Mutex
	store     api.LibraryObjectStore
	content   []byte
	created   int
	completed [][]api.LibraryUploadPart
	refuse    bool
}

func (p *partsStore) CreateMultipartUpload(context.Context, string, api.LibraryObjectMetadata) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.created++
	return "mp-" + strconv.Itoa(p.created), nil
}

func (p *partsStore) PresignUploadPart(_ context.Context, key, uploadID string, number int32, size int64, _ time.Duration) (string, error) {
	return "https://parts.example/" + key + "?upload=" + uploadID + "&part=" + strconv.Itoa(int(number)) + "&size=" + strconv.FormatInt(size, 10), nil
}

func (p *partsStore) CompleteMultipartUpload(ctx context.Context, key, _ string, parts []api.LibraryUploadPart) error {
	p.mu.Lock()
	p.completed = append(p.completed, parts)
	refuse := p.refuse
	p.mu.Unlock()
	if refuse {
		return errors.New("parts missing")
	}
	return p.store.Put(ctx, key, bytes.NewReader(p.content), api.LibraryObjectMetadata{
		ByteSize: int64(len(p.content)), SHA256: digest(p.content), MIMEType: "application/octet-stream",
	})
}

func (p *partsStore) AbortMultipartUpload(context.Context, string, string) error { return nil }

type multipartStart struct {
	ID        string `json:"upload_id"`
	Multipart *struct {
		PartSize int64 `json:"part_size"`
		Parts    []struct {
			Number int32  `json:"number"`
			URL    string `json:"url"`
		} `json:"parts"`
	} `json:"multipart"`
}

func startInParts(t *testing.T, s *apitest.Server, content []byte) *partsStore {
	t.Helper()
	parts := &partsStore{store: s.LibraryStore, content: content}
	s.Artifacts.Multipart = parts
	return parts
}

func TestALargeArtifactIsUploadedInPartsAndKept(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Footage")
	content := bytes.Repeat([]byte("misty footage "), (150<<20)/14)
	parts := startInParts(t, s, content)
	body := map[string]any{"sha256": digest(content), "size": len(content)}

	var first, again multipartStart
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads", body, device()).Want(http.StatusOK).Decode(&first)
	if first.Multipart == nil || first.Multipart.PartSize != 64<<20 || len(first.Multipart.Parts) != 3 {
		t.Fatalf("a %d byte upload was offered %+v", len(content), first.Multipart)
	}
	for index, part := range first.Multipart.Parts {
		if part.Number != int32(index+1) || part.URL == "" {
			t.Fatalf("part %d is %+v", index, part)
		}
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads", body, device()).Want(http.StatusOK).Decode(&again)
	if again.ID != first.ID || again.Multipart == nil || len(again.Multipart.Parts) != 3 || parts.created != 1 {
		t.Fatalf("asking again started another multipart upload: %+v, %d created", again, parts.created)
	}

	complete := "/v1/spaces/" + space + "/artifacts/uploads/" + first.ID + "/complete"
	for _, bad := range []map[string]any{
		{"parts": []map[string]any{}},
		{"parts": []map[string]any{{"number": 0, "etag": "a"}}},
		{"parts": []map[string]any{{"number": 1, "etag": "  "}}},
		{"parts": []map[string]any{{"number": 10001, "etag": "a"}}},
	} {
		ana.Do(http.MethodPost, complete, bad, device()).Want(http.StatusBadRequest)
	}
	if len(parts.completed) != 0 {
		t.Fatal("a malformed completion reached the store")
	}

	finished := map[string]any{"parts": []map[string]any{{"number": 1, "etag": "a"}, {"number": 2, "etag": "b"}, {"number": 3, "etag": "c"}}}
	ana.Do(http.MethodPost, complete, finished, device()).Want(http.StatusOK)
	var created artifact
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts",
		map[string]string{"id": newArtifactID(), "name": "take.mov", "mime": "video/quicktime", "upload_id": first.ID}, device()).
		Want(http.StatusCreated).Decode(&created)
	if created.Size != int64(len(content)) {
		t.Fatalf("the artifact kept %d bytes, want %d", created.Size, len(content))
	}
}

func TestAMultipartUploadTheStoreCannotFinishStaysIncomplete(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Footage")
	content := bytes.Repeat([]byte("unfinished "), (120<<20)/11)
	parts := startInParts(t, s, content)
	parts.refuse = true
	var started multipartStart
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads",
		map[string]any{"sha256": digest(content), "size": len(content)}, device()).Want(http.StatusOK).Decode(&started)
	if started.Multipart == nil || len(started.Multipart.Parts) != 2 {
		t.Fatalf("a %d byte upload was offered %+v", len(content), started.Multipart)
	}
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads/"+started.ID+"/complete",
		map[string]any{"parts": []map[string]any{{"number": 1, "etag": "a"}, {"number": 2, "etag": "b"}}}, device()).
		Want(http.StatusConflict)
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts",
		map[string]string{"id": newArtifactID(), "name": "take.mov", "mime": "video/quicktime", "upload_id": started.ID}, device()).
		Want(http.StatusConflict)
}

func TestArtifactUploadsSayWhenTheStoreCannotSignTransfers(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	space := ana.Space("Footage")
	s.Artifacts.Presigner = nil
	content := []byte("a small clip")
	response := ana.Do(http.MethodPost, "/v1/spaces/"+space+"/artifacts/uploads",
		map[string]any{"sha256": digest(content), "size": len(content)}, device()).Want(http.StatusServiceUnavailable)
	if code := response.Map()["code"]; code != "direct_transfer_unavailable" {
		t.Fatalf("answered code %v", code)
	}
}
