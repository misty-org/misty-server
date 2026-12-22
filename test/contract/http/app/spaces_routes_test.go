package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSpacesToolsRemainMountedAndAuthenticated(t *testing.T) {
	server := newServer(t)
	if err := server.MountHandlers(); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"/v1"} {
		for _, endpoint := range []struct{ method, path string }{
			{"GET", "/spaces"}, {"POST", "/spaces"},
			{"GET", "/spaces/example"}, {"GET", "/spaces/example/members"},
			{"GET", "/spaces/example/messages"}, {"POST", "/spaces/example/messages"},
			{"GET", "/spaces/example/conversations"},
			{"GET", "/spaces/example/library/usage"},
		} {
			t.Run(endpoint.method+prefix+endpoint.path, func(t *testing.T) {
				response := httptest.NewRecorder()
				server.Router.ServeHTTP(response, httptest.NewRequest(endpoint.method, prefix+endpoint.path, nil))
				if response.Code != http.StatusUnauthorized {
					t.Fatalf("status = %d, want 401", response.Code)
				}
			})
		}
	}
}
