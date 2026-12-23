package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
)

const (
	hostTestPhone  = "dev_00000001-0000-4000-8000-000000000000"
	hostTestLaptop = "dev_00000002-0000-4000-8000-000000000000"
	hostTestDesk   = "dev_00000003-0000-4000-8000-000000000000"
)

type hostTestKey struct {
	private *ecdsa.PrivateKey
	jkt     string
}

func newHostTestKey(t *testing.T) hostTestKey {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return hostTestKey{private: private, jkt: security.Thumbprint(&private.PublicKey)}
}

var hostTestCounter atomic.Int64

func hostTestID(prefix string) string {
	return fmt.Sprintf("%s_%016d", prefix, hostTestCounter.Add(1))
}

func (k hostTestKey) proof(t *testing.T, requestID, target, op string, args []byte, at time.Time) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"rid": requestID, "dev": target, "op": op, "ash": security.HostArgsHash(args), "iat": at.Unix(),
		"jti": hostTestID("jti"),
	})
	token.Header["typ"] = security.HostProofType
	token.Header["jwk"] = security.PublicJWK(&k.private.PublicKey)
	raw, err := token.SignedString(k.private)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type hostTestWorld struct {
	phoneServer, hostServer *RealtimeService
	phone, host             *RealtimeClient
	key                     hostTestKey
	remoteControl           atomic.Bool
}

func linkHostTestServers(servers ...*RealtimeService) {
	for _, server := range servers {
		server.hosts.notify = func(_ context.Context, payload []byte) error {
			if len(payload) > db.HostControlLimit {
				return db.ErrHostControlTooLarge
			}
			for _, each := range servers {
				each.receiveHostNotification(payload)
			}
			return nil
		}
	}
}

func newHostTestWorld(t *testing.T) *hostTestWorld {
	t.Helper()
	w := &hostTestWorld{phoneServer: NewRealtimeService(nil, ""), hostServer: NewRealtimeService(nil, ""), key: newHostTestKey(t)}
	w.remoteControl.Store(true)
	linkHostTestServers(w.phoneServer, w.hostServer)
	w.host = &RealtimeClient{UserID: "ana", SessionID: "ses_host", DeviceID: hostTestLaptop, host: true,
		presenceRole: db.PresenceHost, eventPrefix: "host.", Send: make(chan []byte, 64), Done: make(chan struct{})}
	w.hostServer.Register(w.host)
	w.phone = &RealtimeClient{UserID: "ana", SessionID: "ses_phone", DeviceID: hostTestPhone, jkt: w.key.jkt,
		presenceRole: db.PresenceApp, Send: make(chan []byte, 64), Done: make(chan struct{})}
	w.phoneServer.Register(w.phone)
	target := func(_ context.Context, userID, deviceID string) (db.HostTarget, error) {
		if userID != "ana" || deviceID != hostTestLaptop {
			return db.HostTarget{}, nil
		}
		w.hostServer.Mu.RLock()
		live := w.hostServer.connections[w.host.ConnectionID] != nil
		w.hostServer.Mu.RUnlock()
		found := db.HostTarget{Known: true, RemoteControl: w.remoteControl.Load()}
		if live {
			found.Connections = []string{w.host.ConnectionID}
		}
		return found, nil
	}
	w.phoneServer.hosts.target, w.hostServer.hosts.target = target, target
	return w
}

func (w *hostTestWorld) request(t *testing.T, client *RealtimeClient, op string, args string) string {
	t.Helper()
	requestID := hostTestID("req")
	w.send(t, client, requestID, hostTestLaptop, op, args, w.key.proof(t, requestID, hostTestLaptop, op, []byte(args), time.Now()))
	return requestID
}

func (w *hostTestWorld) send(t *testing.T, client *RealtimeClient, requestID, target, op, args, proof string) {
	t.Helper()
	frame, _ := json.Marshal(map[string]any{"type": "host.request", "request_id": requestID, "target_device_id": target,
		"op": op, "args": json.RawMessage(args), "proof": proof})
	w.phoneServer.HandleClientMessage(client, frame)
}

func hostTestFrame(t *testing.T, client *RealtimeClient) map[string]any {
	t.Helper()
	select {
	case payload := <-client.Send:
		var frame map[string]any
		if err := json.Unmarshal(payload, &frame); err != nil {
			t.Fatal(err)
		}
		return frame
	case <-time.After(2 * time.Second):
		t.Fatal("no frame arrived")
		return nil
	}
}

func hostTestQuiet(t *testing.T, client *RealtimeClient) {
	t.Helper()
	select {
	case payload := <-client.Send:
		t.Fatalf("unexpected frame %s", payload)
	case <-time.After(50 * time.Millisecond):
	}
}

func hostTestRefusal(t *testing.T, client *RealtimeClient, requestID string) string {
	t.Helper()
	frame := hostTestFrame(t, client)
	if frame["request_id"] != requestID {
		t.Fatalf("frame for another request: %v", frame)
	}
	if frame["type"] == "host.unavailable" {
		return "unavailable:" + frame["reason"].(string)
	}
	failure, _ := frame["error"].(map[string]any)
	if frame["type"] != "host.answer" || frame["ok"] != false || failure == nil {
		t.Fatalf("not a refusal: %v", frame)
	}
	return failure["code"].(string)
}

func (w *hostTestWorld) answer(fields map[string]any) {
	fields["type"] = "host.answer"
	frame, _ := json.Marshal(fields)
	w.hostServer.HandleClientMessage(w.host, frame)
}

func TestARequestReachesTheComputersHostOnAnotherServerAndItsAnswerComesBack(t *testing.T) {
	w := newHostTestWorld(t)
	requestID := w.request(t, w.phone, "status.get", `{"verbose":true}`)
	asked := hostTestFrame(t, w.host)
	if asked["type"] != "host.request" || asked["request_id"] != requestID || asked["op"] != "status.get" ||
		asked["from_device_id"] != hostTestPhone || asked["from_session_id"] != "ses_phone" || asked["from_jkt"] != w.key.jkt {
		t.Fatalf("the host was asked %v", asked)
	}
	if args, _ := json.Marshal(asked["args"]); string(args) != `{"verbose":true}` {
		t.Fatalf("args arrived as %s", args)
	}
	if _, err := security.VerifyHostProof(asked["proof"].(string), security.HostRequest{RequestID: requestID,
		Target: hostTestLaptop, Op: "status.get", Args: []byte(`{"verbose":true}`)}, w.key.jkt, time.Now(), nil); err != nil {
		t.Fatalf("the computer can't check the proof it was handed: %v", err)
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true, "result": map[string]any{"turns": 1}})
	answered := hostTestFrame(t, w.phone)
	if answered["type"] != "host.answer" || answered["request_id"] != requestID || answered["ok"] != true {
		t.Fatalf("the phone got %v", answered)
	}
	if result, _ := answered["result"].(map[string]any); result["turns"] != float64(1) {
		t.Fatalf("result = %v", answered["result"])
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true})
	hostTestQuiet(t, w.phone)
}

func TestARequestIsCheckedBeforeItLeavesTheServer(t *testing.T) {
	w := newHostTestWorld(t)
	stranger := newHostTestKey(t)
	cases := []struct {
		name string
		send func() string
		want string
	}{
		{"another key's proof", func() string {
			id := hostTestID("req")
			w.send(t, w.phone, id, hostTestLaptop, "status.get", `{}`, stranger.proof(t, id, hostTestLaptop, "status.get", []byte(`{}`), time.Now()))
			return id
		}, "invalid_proof"},
		{"a proof for other args", func() string {
			id := hostTestID("req")
			w.send(t, w.phone, id, hostTestLaptop, "folder.read", `{"path":"b"}`, w.key.proof(t, id, hostTestLaptop, "folder.read", []byte(`{"path":"a"}`), time.Now()))
			return id
		}, "invalid_proof"},
		{"a proof for another computer", func() string {
			id := hostTestID("req")
			w.send(t, w.phone, id, hostTestLaptop, "status.get", `{}`, w.key.proof(t, id, hostTestDesk, "status.get", []byte(`{}`), time.Now()))
			return id
		}, "invalid_proof"},
		{"an old proof", func() string {
			id := hostTestID("req")
			w.send(t, w.phone, id, hostTestLaptop, "status.get", `{}`, w.key.proof(t, id, hostTestLaptop, "status.get", []byte(`{}`), time.Now().Add(-2*time.Minute)))
			return id
		}, "invalid_proof"},
		{"an op the server doesn't relay", func() string { return w.request(t, w.phone, "shell.run", `{}`) }, "op_not_allowed"},
		{"a file op with a wrong name", func() string { return w.request(t, w.phone, "files.Delete", `{}`) }, "op_not_allowed"},
		{"args that aren't an object", func() string { return w.request(t, w.phone, "status.get", `[1]`) }, "invalid"},
		{"args too long", func() string {
			return w.request(t, w.phone, "terminal.input", `{"text":"`+strings.Repeat("a", hostArgsLimit)+`"}`)
		}, "invalid"},
		{"a computer of another account", func() string {
			id := hostTestID("req")
			w.send(t, w.phone, id, hostTestDesk, "status.get", `{}`, w.key.proof(t, id, hostTestDesk, "status.get", []byte(`{}`), time.Now()))
			return id
		}, "unknown_device"},
	}
	for _, item := range cases {
		if got := hostTestRefusal(t, w.phone, item.send()); got != item.want {
			t.Errorf("%s: refused with %q, want %q", item.name, got, item.want)
		}
	}
	hostTestQuiet(t, w.host)

	w.remoteControl.Store(false)
	if got := hostTestRefusal(t, w.phone, w.request(t, w.phone, "status.get", `{}`)); got != "unavailable:off" {
		t.Fatalf("a computer that doesn't allow control: %q", got)
	}
	w.remoteControl.Store(true)
	hostTestQuiet(t, w.host)

	deviceless := &RealtimeClient{UserID: "ana", SessionID: "ses_web", jkt: w.key.jkt, Send: make(chan []byte, 8), Done: make(chan struct{})}
	w.phoneServer.Register(deviceless)
	if got := hostTestRefusal(t, deviceless, w.request(t, deviceless, "status.get", `{}`)); got != "no_device" {
		t.Fatalf("a session with no device: %q", got)
	}
	hostOnly := &RealtimeClient{UserID: "ana", SessionID: "ses_host2", DeviceID: hostTestDesk, jkt: w.key.jkt, host: true,
		presenceRole: db.PresenceHost, Send: make(chan []byte, 8), Done: make(chan struct{})}
	w.phoneServer.Register(hostOnly)
	if got := hostTestRefusal(t, hostOnly, w.request(t, hostOnly, "status.get", `{}`)); got != "invalid" {
		t.Fatalf("a host connection asked another computer: %q", got)
	}
	hostTestQuiet(t, w.host)
}

func TestARequestIDAndAProofAreUsedOnce(t *testing.T) {
	w := newHostTestWorld(t)
	requestID := hostTestID("req")
	proof := w.key.proof(t, requestID, hostTestLaptop, "status.get", []byte(`{}`), time.Now())
	w.send(t, w.phone, requestID, hostTestLaptop, "status.get", `{}`, proof)
	hostTestFrame(t, w.host)
	other := w.key.proof(t, requestID, hostTestLaptop, "status.get", []byte(`{}`), time.Now())
	w.send(t, w.phone, requestID, hostTestLaptop, "status.get", `{}`, other)
	if got := hostTestRefusal(t, w.phone, requestID); got != "duplicate" {
		t.Fatalf("a request id used twice: %q", got)
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true})
	hostTestFrame(t, w.phone)
	w.send(t, w.phone, requestID, hostTestLaptop, "status.get", `{}`, proof)
	if got := hostTestRefusal(t, w.phone, requestID); got != "invalid_proof" {
		t.Fatalf("a proof sent again: %q", got)
	}
	hostTestQuiet(t, w.host)
}

func TestRequestsFromOneSessionAreRateLimited(t *testing.T) {
	w := newHostTestWorld(t)
	limited := 0
	for range hostRequestBurst + 5 {
		if hostTestRefusal(t, w.phone, w.request(t, w.phone, "op.unknown", `{}`)) == "rate_limited" {
			limited++
		}
	}
	if limited == 0 || limited > 5 {
		t.Fatalf("%d requests of a burst of %d were refused", limited, hostRequestBurst+5)
	}
}

func TestOnlyTheAskedHostAnswersAndOnlyOnce(t *testing.T) {
	w := newHostTestWorld(t)
	impostor := &RealtimeClient{UserID: "ana", SessionID: "ses_desk", DeviceID: hostTestDesk, host: true,
		presenceRole: db.PresenceHost, Send: make(chan []byte, 8), Done: make(chan struct{})}
	w.hostServer.Register(impostor)
	requestID := w.request(t, w.phone, "status.get", `{}`)
	hostTestFrame(t, w.host)
	forged, _ := json.Marshal(map[string]any{"type": "host.answer", "request_id": requestID, "ok": true, "result": "forged"})
	w.hostServer.HandleClientMessage(impostor, forged)
	app := &RealtimeClient{UserID: "ana", SessionID: "ses_app", DeviceID: hostTestLaptop, Send: make(chan []byte, 8), Done: make(chan struct{})}
	w.hostServer.Register(app)
	w.hostServer.HandleClientMessage(app, forged)
	hostTestQuiet(t, w.phone)
	w.answer(map[string]any{"request_id": requestID, "ok": false, "error": map[string]any{"code": "refused", "message": "Allow control is off"}})
	if got := hostTestRefusal(t, w.phone, requestID); got != "refused" {
		t.Fatalf("the host's refusal arrived as %q", got)
	}
}

func TestAComputerThatGoesAwayEndsWhatWaitsOnIt(t *testing.T) {
	w := newHostTestWorld(t)
	waiting := w.request(t, w.phone, "status.get", `{}`)
	hostTestFrame(t, w.host)
	streamed := w.request(t, w.phone, "terminal.attach", `{"terminal":"t1"}`)
	hostTestFrame(t, w.host)
	streamID := hostTestID("str")
	w.answer(map[string]any{"request_id": streamed, "ok": true, "stream_id": streamID})
	if frame := hostTestFrame(t, w.phone); frame["stream_id"] != streamID {
		t.Fatalf("stream answer = %v", frame)
	}
	w.hostServer.Unregister(w.host)
	seen := map[string]bool{}
	for range 2 {
		frame := hostTestFrame(t, w.phone)
		switch frame["type"] {
		case "host.unavailable":
			if frame["request_id"] != waiting || frame["reason"] != "gone" {
				t.Fatalf("unavailable = %v", frame)
			}
		case "host.stream_close":
			if frame["stream_id"] != streamID || frame["reason"] != "gone" {
				t.Fatalf("stream close = %v", frame)
			}
		default:
			t.Fatalf("unexpected %v", frame)
		}
		seen[frame["type"].(string)] = true
	}
	if !seen["host.unavailable"] || !seen["host.stream_close"] {
		t.Fatalf("the phone heard %v", seen)
	}
	if got := hostTestRefusal(t, w.phone, w.request(t, w.phone, "status.get", `{}`)); got != "unavailable:asleep" {
		t.Fatalf("a request to a computer with no host: %q", got)
	}
}

func TestAStreamFlowsFromTheHostUntilEitherSideClosesIt(t *testing.T) {
	w := newHostTestWorld(t)
	requestID := w.request(t, w.phone, "terminal.attach", `{"terminal":"t1"}`)
	hostTestFrame(t, w.host)
	streamID := hostTestID("str")
	w.answer(map[string]any{"request_id": requestID, "ok": true, "stream_id": streamID, "result": map[string]any{"cols": 80}})
	hostTestFrame(t, w.phone)
	for seq := range 3 {
		frame, _ := json.Marshal(map[string]any{"type": "host.stream", "stream_id": streamID, "seq": seq, "data": "output"})
		w.hostServer.HandleClientMessage(w.host, frame)
		got := hostTestFrame(t, w.phone)
		if got["type"] != "host.stream" || got["seq"] != float64(seq) || got["data"] != "output" {
			t.Fatalf("stream frame = %v", got)
		}
	}
	closeFrame, _ := json.Marshal(map[string]any{"type": "host.stream_close", "stream_id": streamID})
	w.phoneServer.HandleClientMessage(w.phone, closeFrame)
	if got := hostTestFrame(t, w.host); got["type"] != "host.stream_close" || got["stream_id"] != streamID {
		t.Fatalf("the host heard %v", got)
	}
	late, _ := json.Marshal(map[string]any{"type": "host.stream", "stream_id": streamID, "seq": 9, "data": "late"})
	w.hostServer.HandleClientMessage(w.host, late)
	if got := hostTestFrame(t, w.host); got["type"] != "host.stream_close" || got["reason"] != "gone" {
		t.Fatalf("a closed stream kept flowing: %v", got)
	}
	hostTestQuiet(t, w.phone)

	again := w.request(t, w.phone, "terminal.attach", `{"terminal":"t2"}`)
	hostTestFrame(t, w.host)
	second := hostTestID("str")
	w.answer(map[string]any{"request_id": again, "ok": true, "stream_id": second})
	hostTestFrame(t, w.phone)
	big, _ := json.Marshal(map[string]any{"type": "host.stream", "stream_id": second, "seq": 0, "data": strings.Repeat("x", 7900)})
	w.hostServer.HandleClientMessage(w.host, big)
	if got := hostTestFrame(t, w.phone); got["type"] != "host.stream_close" || got["reason"] != "too_large" {
		t.Fatalf("an oversized stream frame: %v", got)
	}
	if got := hostTestFrame(t, w.host); got["type"] != "host.stream_close" || got["reason"] != "too_large" {
		t.Fatalf("the host wasn't told: %v", got)
	}
}

func TestAnAnswerTooLargeToRelayIsRefusedNotLost(t *testing.T) {
	w := newHostTestWorld(t)
	requestID := w.request(t, w.phone, "folder.read", `{"path":"notes.md"}`)
	hostTestFrame(t, w.host)
	w.answer(map[string]any{"request_id": requestID, "ok": true, "result": strings.Repeat("y", db.HostControlLimit)})
	if got := hostTestRefusal(t, w.phone, requestID); got != "too_large" {
		t.Fatalf("an oversized answer arrived as %q", got)
	}
}

func TestALongRequestReachesAnotherServerWhole(t *testing.T) {
	w := newHostTestWorld(t)
	text := strings.Repeat("é", 5<<10)
	w.request(t, w.phone, "terminal.input", `{"text":"`+text+`"}`)
	got := hostTestFrame(t, w.host)
	if args, _ := got["args"].(map[string]any); args["text"] != text {
		t.Fatalf("a long request arrived as %v", got["type"])
	}
}

func TestARequestNobodyAnswersTimesOut(t *testing.T) {
	previous := hostRequestTTL
	hostRequestTTL = 50 * time.Millisecond
	defer func() { hostRequestTTL = previous }()
	w := newHostTestWorld(t)
	requestID := w.request(t, w.phone, "status.get", `{}`)
	hostTestFrame(t, w.host)
	if got := hostTestRefusal(t, w.phone, requestID); got != "timeout" {
		t.Fatalf("an unanswered request: %q", got)
	}
	w.answer(map[string]any{"request_id": requestID, "ok": true})
	hostTestQuiet(t, w.phone)
}

func TestAComputersPresenceReachesOnlyItsOwnersApps(t *testing.T) {
	w := newHostTestWorld(t)
	other := &RealtimeClient{UserID: "bo", SessionID: "ses_bo", Send: make(chan []byte, 8), Done: make(chan struct{})}
	w.phoneServer.Register(other)
	on, remote := true, true
	if err := w.hostServer.routeHost(hostRoute{Kind: hostRoutePresence, User: "ana", Device: hostTestLaptop, Online: &on, RemoteControl: &remote}); err != nil {
		t.Fatal(err)
	}
	got := hostTestFrame(t, w.phone)
	if got["type"] != "device.presence" || got["device_id"] != hostTestLaptop || got["online"] != true || got["remote_control"] != true {
		t.Fatalf("presence = %v", got)
	}
	hostTestQuiet(t, w.host)
	hostTestQuiet(t, other)
}

func TestAConnectionIsTheDeviceItsSessionWasBoundTo(t *testing.T) {
	s := NewRealtimeService(nil, "")
	client := &RealtimeClient{UserID: "ana", SessionID: "ses_phone", DeviceID: hostTestPhone, Send: make(chan []byte, 8), Done: make(chan struct{})}
	s.Register(client)
	defer s.Unregister(client)
	hello, _ := json.Marshal(map[string]any{"type": "device.hello", "device_id": hostTestLaptop, "name": "Laptop", "platform": "macos"})
	s.HandleClientMessage(client, hello)
	got := hostTestFrame(t, client)
	if got["type"] != "device.refused" || got["code"] != "device_mismatch" || got["device_id"] != hostTestLaptop {
		t.Fatalf("claiming another computer: %v", got)
	}
	if client.DeviceID != hostTestPhone {
		t.Fatalf("the connection became %q", client.DeviceID)
	}
	hostHello, _ := json.Marshal(map[string]any{"type": "host.hello", "name": "Laptop", "platform": "macos", "remote_control": true})
	s.HandleClientMessage(client, hostHello)
	hostTestQuiet(t, client)
}
