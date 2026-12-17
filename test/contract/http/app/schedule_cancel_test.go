package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScheduleCancelRequiresAuthentication(t *testing.T) {
	server := newServer(t)
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/spaces/space/schedules/schedule/runs/attempt/cancel", nil)
	rec := httptest.NewRecorder()
	server.Router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status: %d", rec.Code)
	}
}
