package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	. "github.com/misty-org/misty-server/internal/app"
)

func TestAgentRoutesRequireAuthentication(t *testing.T) {
	server, err := CreateServer()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/v1/spaces/space-1/notes",
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		server.Router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s status = %d, want 401", path, rec.Code)
		}
	}
}
