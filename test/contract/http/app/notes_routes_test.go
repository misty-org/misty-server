package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	. "github.com/misty-org/misty-server/internal/app"
)

func noteRouteTestServer(t *testing.T) *Server {
	t.Helper()
	server := newServer(t)
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	return server
}

func TestNoteRoutesRequireAuthentication(t *testing.T) {
	server := noteRouteTestServer(t)

	recorder := httptest.NewRecorder()
	server.Router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/spaces/space-1/notes/note-1", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("note status = %d, want 401", recorder.Code)
	}
}

func TestNoteRoutesAreMountedOnlyUnderV1(t *testing.T) {
	server := noteRouteTestServer(t)

	for _, path := range []string{"/spaces/space-1/notes/note-1", "/api/spaces/space-1/notes/note-1"} {
		recorder := httptest.NewRecorder()
		server.Router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", path, recorder.Code)
		}
	}
	for _, path := range []string{
		"/v1/spaces/space-1/notes/note-1",
	} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		recorder := httptest.NewRecorder()
		server.Router.ServeHTTP(recorder, request)
		if recorder.Code == http.StatusNotFound {
			t.Fatalf("GET %s returned 404, want the route to be mounted", path)
		}
	}
}
