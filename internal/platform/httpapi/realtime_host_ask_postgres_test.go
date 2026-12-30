package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func TestAnHTTPRequestCrossesServersThroughPostgres(t *testing.T) {
	w := newQueueWorld(t, "http_requests")
	phoneServer := NewRealtimeService(w.database, w.database.DSN)
	hostServer := NewRealtimeService(w.database, w.database.DSN)
	for _, server := range []*RealtimeService{phoneServer, hostServer} {
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		defer server.Close()
	}
	router := chi.NewRouter()
	router.Use(accounts.SessionMiddleware)
	router.Post("/v1/me/computers/{deviceID}/requests", askComputerRoute(w.database, phoneServer))
	const path = "/v1/me/computers/" + hostTestLaptop + "/requests"

	ask := func(from testkit.BoundSession, op string) (string, <-chan *httptest.ResponseRecorder) {
		id, args := hostTestID("req"), `{"path":"/Users/ana"}`
		body := map[string]any{"request_id": id, "op": op, "args": json.RawMessage(args),
			"proof": from.Key.HostProof(security.HostRequest{RequestID: id, Target: hostTestLaptop, Op: op, Args: []byte(args)})}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- doOwnerJSON(t, router, from, "", http.MethodPost, path, body) }()
		return id, answered
	}
	answer := func(answered <-chan *httptest.ResponseRecorder, status int) askTestAnswer {
		t.Helper()
		select {
		case rec := <-answered:
			var got askTestAnswer
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != status {
				t.Fatalf("answered %d %s, want %d", rec.Code, rec.Body.String(), status)
			}
			return got
		case <-time.After(10 * time.Second):
			t.Fatal("no answer")
			return askTestAnswer{}
		}
	}
	refused := func(from testkit.BoundSession, op, want string) {
		t.Helper()
		_, answered := ask(from, op)
		if got := answer(answered, http.StatusOK); got.OK || got.Error == nil || got.Error.Code != want {
			t.Fatalf("%s: %+v, want %q", op, got, want)
		}
	}

	refused(w.phone, "workspace.files.list", "two_factor_required")
	w.turnOnTwoFactor(t)
	refused(w.phone, "workspace.files.list", "off")
	if _, err := w.database.SetDeviceRemoteControl(t.Context(), w.userID, hostTestLaptop, true); err != nil {
		t.Fatal(err)
	}
	refused(w.phone, "workspace.files.list", "asleep")
	refused(w.host, "workspace.files.list", "invalid")
	noDevice := mintBoundSession(t, w.database, w.userID)
	_, answered := ask(noDevice, "workspace.files.list")
	answer(answered, http.StatusForbidden)
	_, answered = ask(testkit.BoundSession{Key: testkit.NewProofKey()}, "workspace.files.list")
	answer(answered, http.StatusUnauthorized)

	host := &RealtimeClient{UserID: w.userID, SessionID: w.host.PublicID(), DeviceID: hostTestLaptop, host: true,
		presenceRole: db.PresenceHost, eventPrefix: "host.", Send: make(chan []byte, 64), Done: make(chan struct{})}
	hostServer.Register(host)
	defer hostServer.Unregister(host)
	hostServer.enterPresence(host)

	id, answered := ask(w.phone, "workspace.files.list")
	asked := hostTestFrameOf(t, host, "host.request")
	if asked["request_id"] != id || asked["from_device_id"] != hostTestPhone || asked["from_jkt"] != w.phone.Key.Thumbprint() ||
		asked["from_session_id"] != w.phone.PublicID() || asked["two_factor_verified"] != true {
		t.Fatalf("the host was asked %v", asked)
	}
	peers, err := phoneServer.DevicePeers(t.Context(), w.userID)
	if err != nil {
		t.Fatal(err)
	}
	for _, peer := range peers {
		if peer.ID == hostTestPhone && peer.Online {
			t.Fatal("a request over HTTP shows the phone as online")
		}
	}
	say := func(frame map[string]any) {
		payload, _ := json.Marshal(frame)
		hostServer.HandleClientMessage(host, payload)
	}
	stream := hostTestID("str")
	say(map[string]any{"type": "host.answer", "request_id": id, "ok": true, "stream_id": stream, "result": map[string]bool{"in_pieces": true}})
	whole, _ := json.Marshal(map[string]string{"text": string(make([]byte, 60_000))})
	pieces := (len(whole) + 4095) / 4096
	for piece := range pieces {
		say(map[string]any{"type": "host.stream", "stream_id": stream, "seq": piece + 1,
			"data": askTestPiece(piece, pieces, whole[piece*4096:min(len(whole), (piece+1)*4096)])})
	}
	say(map[string]any{"type": "host.stream_close", "stream_id": stream})
	if got := answer(answered, http.StatusOK); !got.OK || string(got.Result) != string(whole) {
		t.Fatalf("%d bytes arrived as %d", len(whole), len(got.Result))
	}

	// Signing out reaches the server that holds the request through Postgres.
	_, answered = ask(w.phone, "workspace.files.list")
	hostTestFrameOf(t, host, "host.request")
	if _, err := w.database.SignOutAccountSession(t.Context(), w.userID, w.phone.PublicID()); err != nil {
		t.Fatal(err)
	}
	answer(answered, http.StatusUnauthorized)
}
