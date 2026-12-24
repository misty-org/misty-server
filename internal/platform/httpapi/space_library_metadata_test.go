package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
)

func TestWriteLibraryErrorMapsSpaceLimitsTo413(t *testing.T) {
	t.Run("space storage limit maps to 413 storage_limit", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeLibraryError(rec, db.ErrSpaceStorageLimit)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413: %s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body["code"] != "storage_limit" || body["error"] != "storage_limit" {
			t.Fatalf("body = %v, want code=storage_limit error=storage_limit", body)
		}
	})

	t.Run("space upload limit maps to 413 space_upload_limit_reached", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeLibraryError(rec, db.ErrSpaceUploadLimit)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413: %s", rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if body["code"] != "space_upload_limit_reached" {
			t.Fatalf("body = %v, want code=space_upload_limit_reached", body)
		}
	})
}
