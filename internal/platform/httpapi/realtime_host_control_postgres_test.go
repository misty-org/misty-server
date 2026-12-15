package api

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

func hostTestFrameOf(t *testing.T, client *RealtimeClient, kind string) map[string]any {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case payload := <-client.Send:
			var frame map[string]any
			if err := json.Unmarshal(payload, &frame); err != nil {
				t.Fatal(err)
			}
			if frame["type"] == kind {
				return frame
			}
		case <-deadline:
			t.Fatalf("no %s frame", kind)
			return nil
		}
	}
}

func TestARequestCrossesServersThroughPostgres(t *testing.T) {
	if os.Getenv("TEST_DB_NAME") == "" {
		t.Skip("requires a test database")
	}
	database := testkit.OpenDatabase(t)
	ctx := t.Context()
	user, err := database.CreateUser("host-control-servers@example.test", "password123")
	if err != nil {
		t.Fatal(err)
	}
	laptopSession := testkit.NewDeviceSession(t, database, user.ID, "Laptop", hostTestLaptop)
	phoneSession := testkit.NewDeviceSession(t, database, user.ID, "Phone", hostTestPhone)
	hostSID, err := security.GenerateSecureToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CreateHostSession(ctx, security.HashToken(laptopSession.SID), db.NewSession{
		SessionHash: security.HashToken(hostSID), RefreshHash: security.HashToken(hostSID + "-refresh"), UserID: user.ID,
		JKT: testkit.NewProofKey().Thumbprint(), Name: "Host", Client: db.SessionClientHost, Expires: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	device, client, err := database.RealtimeSessionDevice(ctx, user.ID, security.SessionPublicID(hostSID))
	if err != nil || device != hostTestLaptop || client != db.SessionClientHost {
		t.Fatalf("the host's session reads as %q, %q, %v", device, client, err)
	}

	phoneServer := NewRealtimeService(database, database.DSN)
	hostServer := NewRealtimeService(database, database.DSN)
	for _, server := range []*RealtimeService{phoneServer, hostServer} {
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		defer server.Close()
	}
	key := newHostTestKey(t)
	phone := &RealtimeClient{UserID: user.ID, SessionID: phoneSession.PublicID(), DeviceID: hostTestPhone, jkt: key.jkt,
		presenceRole: db.PresenceApp, Send: make(chan []byte, 64), Done: make(chan struct{})}
	phoneServer.Register(phone)
	defer phoneServer.Unregister(phone)
	phoneServer.enterPresence(phone)
	host := &RealtimeClient{UserID: user.ID, SessionID: security.SessionPublicID(hostSID), DeviceID: hostTestLaptop, host: true,
		presenceRole: db.PresenceHost, eventPrefix: "host.", Send: make(chan []byte, 64), Done: make(chan struct{})}
	hostServer.Register(host)
	defer hostServer.Unregister(host)
	hostServer.enterPresence(host)
	if presence := hostTestFrameOf(t, phone, "device.presence"); presence["device_id"] != hostTestLaptop || presence["online"] != true {
		t.Fatalf("presence = %v", presence)
	}

	hello, _ := json.Marshal(map[string]any{"type": "host.hello", "name": "Laptop", "platform": "macos", "remote_control": true})
	hostServer.HandleClientMessage(host, hello)
	if presence := hostTestFrameOf(t, phone, "device.presence"); presence["remote_control"] != true {
		t.Fatalf("presence after hello = %v", presence)
	}
	if _, _, err := database.SetDeviceReadiness(ctx, host.ConnectionID, user.ID, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	// A desktop window on the same machine cannot grant background readiness.
	if _, err := database.EnterDevicePresence(ctx, user.ID, hostTestLaptop, "desktop.mock", db.PresenceApp); err != nil {
		t.Fatal(err)
	}
	if _, _, err := database.SetDeviceReadiness(ctx, "desktop.mock", user.ID, []string{"codex"}); err != nil {
		t.Fatal(err)
	}
	peers, err := phoneServer.DevicePeers(ctx, user.ID)
	if err != nil || len(peers) != 1 || !peers[0].HostOnline || !peers[0].RemoteControl || !peers[0].Main {
		t.Fatalf("peers = %+v, %v", peers, err)
	}

	if engines := peers[0].ReadyHostEngines; len(engines) != 1 || engines[0] != "claude" {
		t.Fatalf("Background readiness included a desktop-only engine: %v", engines)
	}
	requestID := hostTestID("req")
	frame, _ := json.Marshal(map[string]any{"type": "host.request", "request_id": requestID, "target_device_id": hostTestLaptop,
		"op": "status.get", "args": map[string]any{}, "proof": key.proof(t, requestID, hostTestLaptop, "status.get", []byte(`{}`), time.Now())})
	phoneServer.HandleClientMessage(phone, frame)
	asked := hostTestFrameOf(t, host, "host.request")
	if asked["request_id"] != requestID || asked["from_device_id"] != hostTestPhone {
		t.Fatalf("the host was asked %v", asked)
	}
	answer, _ := json.Marshal(map[string]any{"type": "host.answer", "request_id": requestID, "ok": true, "result": map[string]any{"turns": 0}})
	hostServer.HandleClientMessage(host, answer)
	if answered := hostTestFrameOf(t, phone, "host.answer"); answered["request_id"] != requestID || answered["ok"] != true {
		t.Fatalf("the phone got %v", answered)
	}

	hostServer.Unregister(host)
	if presence := hostTestFrameOf(t, phone, "device.presence"); presence["online"] != false {
		t.Fatalf("presence after the host left = %v", presence)
	}
	if target, err := database.HostControlTarget(ctx, user.ID, hostTestLaptop); err != nil || len(target.Connections) != 0 {
		t.Fatalf("the host's presence outlived it: %+v, %v", target, err)
	}
	peers, err = phoneServer.DevicePeers(ctx, user.ID)
	if err != nil || len(peers) != 1 || len(peers[0].ReadyHostEngines) != 0 || peers[0].HostOnline {
		t.Fatalf("Readiness outlived the background host: %+v %v", peers, err)
	}
	late := hostTestID("req")
	frame, _ = json.Marshal(map[string]any{"type": "host.request", "request_id": late, "target_device_id": hostTestLaptop,
		"op": "status.get", "proof": key.proof(t, late, hostTestLaptop, "status.get", []byte(`{}`), time.Now())})
	phoneServer.HandleClientMessage(phone, frame)
	if unavailable := hostTestFrameOf(t, phone, "host.unavailable"); unavailable["reason"] != "asleep" {
		t.Fatalf("a request to a computer whose host left = %v", unavailable)
	}
}
