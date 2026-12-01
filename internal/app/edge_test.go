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
	relay := &irohRelay{proxy: answering("relay"), access: answering("access")}
	edge := edgeHandler(answering("api"), answering("rooms"), answering("livekit"), relay)
	cases := map[string]string{
		"/v1/collab":              "rooms",
		"/v1/collab/rooms/x":      "rooms",
		"/v1/collabs":             "api",
		"/v1/calls/rtc/validate":  "livekit",
		"/v1/calls/config":        "api",
		"/v1/relay/":              "relay",
		"/v1/relay-access":        "access",
		"/v1/relay-access/x":      "api",
		"/v1/spaces":              "api",
		"/v1/blobs/token-of-blob": "api",
	}
	for path, want := range cases {
		recorder := httptest.NewRecorder()
		edge.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if got, _, _ := strings.Cut(recorder.Body.String(), " "); got != want {
			t.Errorf("%s went to %s, want %s", path, got, want)
		}
	}
	bare := edgeHandler(answering("api"), nil, nil, nil)
	for _, path := range []string{"/v1/collab/x", "/v1/calls/rtc", "/v1/relay/", "/v1/relay-access"} {
		recorder := httptest.NewRecorder()
		bare.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if !strings.HasPrefix(recorder.Body.String(), "api ") {
			t.Errorf("with no services %s went to %q", path, recorder.Body.String())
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
	for _, path := range []string{"/v1/collab/x", "/v1/calls/rtc", "/v1/relay/", "/v1/blobs/t"} {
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

func TestLiveKitIsProxiedOnlyWhenBothAddressesAreSet(t *testing.T) {
	t.Setenv("LIVEKIT_URL", "")
	t.Setenv("LIVEKIT_ADMIN_URL", "")
	if proxy, err := liveKitProxyFromEnv(); proxy != nil || err != nil {
		t.Fatalf("unset LiveKit gave %v %v", proxy, err)
	}
	t.Setenv("LIVEKIT_URL", "wss://calls.example")
	t.Setenv("LIVEKIT_ADMIN_URL", "not a url")
	if _, err := liveKitProxyFromEnv(); err == nil {
		t.Fatal("a relative LiveKit admin address was taken")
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

func TestTheIrohRelayAddressMustBeAPlainAbsoluteURL(t *testing.T) {
	for _, bad := range []string{"relay.example/v1/relay", "ftp://relay.example/", "https://user@relay.example/", "https://relay.example/?a=1", "https://relay.example/#x", "https:///path"} {
		t.Setenv("IROH_RELAY_URL", bad)
		if _, err := irohRelayURLFromEnv(); err == nil {
			t.Errorf("%q was taken as the relay address", bad)
		}
	}
	t.Setenv("IROH_RELAY_URL", "https://misty.example/v1/relay")
	if got, err := irohRelayURLFromEnv(); err != nil || got != "https://misty.example/v1/relay/" {
		t.Fatalf("relay address %q %v", got, err)
	}
	t.Setenv("IROH_RELAY_URL", "")
	if relay, err := irohRelayFromEnv(nil); relay != nil || err != nil {
		t.Fatalf("an unset relay gave %v %v", relay, err)
	}
	t.Setenv("IROH_RELAY_URL", "https://misty.example/v1/relay/")
	t.Setenv("IROH_RELAY_ACCESS_TOKEN", "")
	t.Setenv("IROH_RELAY_ADMIN_URL", "relative")
	if _, err := irohRelayFromEnv(nil); err == nil {
		t.Fatal("a relative relay admin address was taken")
	}
	t.Setenv("IROH_RELAY_ADMIN_URL", "http://127.0.0.1:3340")
	t.Setenv("IROH_RELAY_ACCESS_TOKEN", "relay-secret")
	relay, err := irohRelayFromEnv(nil)
	if err != nil || relay.proxy == nil || relay.access == nil {
		t.Fatalf("a configured relay gave %+v %v", relay, err)
	}
}
