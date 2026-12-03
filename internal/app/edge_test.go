package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func answering(name string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, name+" "+r.URL.Path) })
}

func TestTheEdgeSendsEachPathToItsOwnService(t *testing.T) {
	edge := edgeHandler(answering("api"), answering("rooms"), answering("livekit"))
	cases := map[string]string{
		"/v1/collab":             "rooms",
		"/v1/collab/rooms/x":     "rooms",
		"/v1/collabs":            "api",
		"/v1/calls/rtc/validate": "livekit",
		"/v1/calls/config":       "api",
		"/v1/spaces":             "api",
		"/v1/blobs/x":            "api",
	}
	for path, want := range cases {
		recorder := httptest.NewRecorder()
		edge.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if got, _, _ := strings.Cut(recorder.Body.String(), " "); got != want {
			t.Errorf("%s went to %s, want %s", path, got, want)
		}
	}
}

func TestOnlyStreamsAndTransfersKeepTheirConnectionsOpen(t *testing.T) {
	socket := httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	socket.Header.Set("Upgrade", "WebSocket")
	socket.Header.Set("Connection", "keep-alive, Upgrade")
	if !isLongLivedRequest(socket) || !IsWebSocketRequest(socket) {
		t.Fatal("a websocket upgrade was not long-lived")
	}
	for _, path := range []string{"/v1/collab/x", "/v1/calls/rtc"} {
		if !isLongLivedRequest(httptest.NewRequest(http.MethodGet, path, nil)) {
			t.Errorf("%s was not long-lived", path)
		}
	}
	if isLongLivedRequest(httptest.NewRequest(http.MethodGet, "/v1/spaces", nil)) {
		t.Fatal("an ordinary request was long-lived")
	}
	for path, want := range map[string]bool{
		"/v1/spaces/s/artifacts/a/content": true, "/v1/spaces/s/attachments/a/download": true,
		"/v1/x/preview": true, "/v1/x/thumbnail": true, "/v1/spaces": false, "/content": false,
	} {
		if got := IsTransferRequest(httptest.NewRequest(http.MethodGet, path, nil)); got != want {
			t.Errorf("%s transfer = %v", path, got)
		}
	}
}

func TestTheWriteDeadlineMiddlewarePassesEveryRequestOn(t *testing.T) {
	server := httptest.NewServer(WriteDeadlineMiddleware(answering("api")))
	defer server.Close()
	for _, path := range []string{"/v1/spaces", "/v1/x/content", "/v1/collab/room"} {
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if string(body) != "api "+path {
			t.Fatalf("%s answered %q", path, body)
		}
	}
	if built := NewHTTPServer(":0", answering("api")); built.ReadHeaderTimeout == 0 || built.MaxHeaderBytes == 0 || built.Handler == nil {
		t.Fatal("the HTTP server was built without its limits")
	}
}

func TestLiveKitIsProxiedToItsAdminAddress(t *testing.T) {
	for _, bad := range []string{"", "not a url"} {
		t.Setenv("LIVEKIT_ADMIN_URL", bad)
		if _, err := liveKitProxyFromEnv(); err == nil {
			t.Fatalf("the LiveKit admin address %q was taken", bad)
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path+" "+r.Header.Get("X-Forwarded-Proto"))
	}))
	defer upstream.Close()
	t.Setenv("LIVEKIT_ADMIN_URL", upstream.URL+"/base/")
	proxy, err := liveKitProxyFromEnv()
	if err != nil || proxy == nil {
		t.Fatalf("LiveKit proxy %v %v", proxy, err)
	}
	for path, want := range map[string]string{"/v1/calls/rtc/validate": "/base/rtc/validate", "/v1/calls": "/base/"} {
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if got, _, _ := strings.Cut(recorder.Body.String(), " "); got != want {
			t.Errorf("%s reached LiveKit as %q, want %q", path, got, want)
		}
	}
}
