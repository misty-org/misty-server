package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	. "github.com/misty-org/misty-server/internal/platform/httpapi"

	"github.com/misty-org/misty-server/internal/platform/db"
)

type stubPresigner struct {
	putKey, getKey   string
	putTTL, getTTL   time.Duration
	getFilename      string
	putMetadata      LibraryObjectMetadata
	presignPutCalled bool
}

func (p *stubPresigner) PresignPut(_ context.Context, key string, metadata LibraryObjectMetadata, ttl time.Duration) (PresignedTransfer, error) {
	p.presignPutCalled, p.putKey, p.putMetadata, p.putTTL = true, key, metadata, ttl
	return PresignedTransfer{
		URL:    "https://account.r2.cloudflarestorage.com/misty/" + key + "?X-Amz-Signature=abc",
		Method: http.MethodPut,
		Headers: map[string]string{
			"Content-Type":          metadata.MIMEType,
			"x-amz-checksum-sha256": "checksum",
		},
		ExpiresAt: time.Now().Add(ttl).UTC(),
	}, nil
}

func (p *stubPresigner) PresignGet(_ context.Context, key, filename string, ttl time.Duration) (PresignedDownload, error) {
	p.getKey, p.getFilename, p.getTTL = key, filename, ttl
	return PresignedDownload{
		URL:       "https://account.r2.cloudflarestorage.com/misty/" + key + "?X-Amz-Signature=def",
		ExpiresAt: time.Now().Add(ttl).UTC(),
		Filename:  filename,
	}, nil
}

func directTransferService(t *testing.T, presigner LibraryObjectPresigner) *SpaceLibraryService {
	t.Helper()
	return &SpaceLibraryService{
		Store:        NewMemoryLibraryObjectStore(),
		UploadLimits: DefaultUploadLimits(),
		Presigner:    presigner,
		Transfers:    TransferTTLs{UploadURLTTL: 15 * time.Minute, DownloadURLTTL: 2 * time.Minute},
	}
}

func TestUploadTransferReturnsAbsoluteSignedPutWithoutMistyCredentials(t *testing.T) {
	presigner := &stubPresigner{}
	service := directTransferService(t, presigner)
	digest := sha256.Sum256([]byte("direct upload fixture"))
	upload := &db.LibraryUpload{
		ID: "upload_1", SpaceID: "space_1", ObjectKey: "library/directfixture01",
		RequestedByteSize: 21, ClientSHA256: hex.EncodeToString(digest[:]), ClientDeclaredMIMEType: "text/plain",
	}

	transfer, err := service.UploadTransfer(context.Background(), upload, "misty-upload-token", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	if !presigner.presignPutCalled {
		t.Fatal("uploadTransfer() did not sign an R2 PUT")
	}
	if presigner.putKey != upload.ObjectKey {
		t.Fatalf("signed key = %q, want %q", presigner.putKey, upload.ObjectKey)
	}
	if presigner.putMetadata.ByteSize != upload.RequestedByteSize || presigner.putMetadata.SHA256 != upload.ClientSHA256 {
		t.Fatalf("signed metadata = %#v", presigner.putMetadata)
	}
	if presigner.putTTL != 15*time.Minute {
		t.Fatalf("upload TTL = %s, want 15m", presigner.putTTL)
	}
	if _, leaked := transfer.Headers[LibraryUploadTokenHeader]; leaked {
		t.Fatalf("signed transfer leaked the Misty upload token: %#v", transfer.Headers)
	}
	if transfer.URL[:8] != "https://" {
		t.Fatalf("URL = %q, want an absolute https URL", transfer.URL)
	}
}

func TestUploadTransferRefusesWhenTheStoreCannotSign(t *testing.T) {
	service := &SpaceLibraryService{Store: NewMemoryLibraryObjectStore(), UploadLimits: DefaultUploadLimits()}
	upload := &db.LibraryUpload{ID: "upload_1", SpaceID: "space_1", ObjectKey: "library/proxyfixture001", ClientDeclaredMIMEType: "text/plain"}

	_, err := service.UploadTransfer(context.Background(), upload, "misty-upload-token", time.Now().Add(time.Hour))
	if !errors.Is(err, ErrLibraryDirectTransferUnavailable) {
		t.Fatalf("err = %v, want ErrLibraryDirectTransferUnavailable", err)
	}
}

func TestWriteDownloadRefusesWhenTheStoreCannotSign(t *testing.T) {
	service := &SpaceLibraryService{Store: NewMemoryLibraryObjectStore(), UploadLimits: DefaultUploadLimits()}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/spaces/space_1/attachments/attachment_1/download", nil)
	service.WriteDownload(recorder, request, &db.LibraryDownload{ObjectKey: "library/downloadfixture1", Filename: "a.txt", MIMEType: "text/plain", ByteSize: 1, SHA256: "0"})
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "library_direct_transfer_unavailable") {
		t.Fatalf("unsigned download = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestWriteDownloadReturnsSignedDescriptorInsteadOfBytes(t *testing.T) {
	presigner := &stubPresigner{}
	service := directTransferService(t, presigner)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/spaces/space_1/attachments/attachment_1/download", nil)
	download := &db.LibraryDownload{
		ObjectKey: "library/downloadfixture1", Filename: "quarterly report.pdf",
		MIMEType: "application/pdf", ByteSize: 4096, SHA256: "0",
	}

	service.WriteDownload(recorder, request, download)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	var descriptor PresignedDownload
	if err := json.Unmarshal(recorder.Body.Bytes(), &descriptor); err != nil {
		t.Fatalf("response was not a signed descriptor: %v (%s)", err, recorder.Body.String())
	}
	if descriptor.URL == "" || descriptor.Filename != "quarterly report.pdf" {
		t.Fatalf("descriptor = %#v", descriptor)
	}
	if presigner.getKey != download.ObjectKey {
		t.Fatalf("signed key = %q, want %q", presigner.getKey, download.ObjectKey)
	}
	if presigner.getTTL != 2*time.Minute {
		t.Fatalf("download TTL = %s, want 2m", presigner.getTTL)
	}
	if descriptor.ExpiresAt.IsZero() || !descriptor.ExpiresAt.After(time.Now()) {
		t.Fatalf("ExpiresAt = %s, want a future expiry", descriptor.ExpiresAt)
	}
}

func TestDirectTransferFollowsStoreCapability(t *testing.T) {
	signing, err := NewSpaceLibraryService(&db.Database{}, &S3LibraryObjectStore{Bucket: "misty", Presigner: &recordingPresigner{}}, DefaultUploadLimits())
	if err != nil {
		t.Fatal(err)
	}
	if !signing.DirectTransfersActive() {
		t.Fatal("a signing store did not enable direct transfer")
	}

	local, err := NewSpaceLibraryService(&db.Database{}, NewMemoryLibraryObjectStore(), DefaultUploadLimits())
	if err != nil {
		t.Fatal(err)
	}
	if local.DirectTransfersActive() {
		t.Fatal("a store that cannot sign reported direct transfer as active")
	}
}

func TestTransferTTLsMustStayBounded(t *testing.T) {
	service := &SpaceLibraryService{Store: NewMemoryLibraryObjectStore(), UploadLimits: DefaultUploadLimits()}

	if err := service.ConfigureTransfers(TransferTTLs{UploadURLTTL: 48 * time.Hour, DownloadURLTTL: 2 * time.Minute}); err == nil {
		t.Fatal("configureTransfers() accepted a 48h upload URL lifetime")
	}
	if err := service.ConfigureTransfers(DefaultTransferTTLs()); err != nil {
		t.Fatalf("configureTransfers(defaults) = %v", err)
	}
}
