package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/security"
)

type devicePeersMessage struct {
	Type     string       `json:"type"`
	DeviceID string       `json:"device_id"`
	Code     string       `json:"code"`
	Devices  []DevicePeer `json:"devices"`
}

func deviceHello(n int, addrs ...string) []byte {
	payload, _ := json.Marshal(map[string]any{
		"type":        "device.hello",
		"device_id":   deviceTestID(n),
		"name":        fmt.Sprintf("Computer %d", n),
		"platform":    "macos",
		"endpoint_id": deviceTestEndpoint(n),
		"addrs":       addrs,
	})
	return payload
}

func deviceTestID(n int) string { return fmt.Sprintf("dev_%08x-0000-4000-8000-000000000000", n) }

func deviceTestEndpoint(n int) string { return strings.Repeat(fmt.Sprintf("%02x", n), 32) }

func registeredClient(service *RealtimeService, userID, sessionID string) *RealtimeClient {
	client := &RealtimeClient{UserID: userID, SessionID: sessionID, Send: make(chan []byte, 64), Done: make(chan struct{})}
	service.Register(client)
	return client
}

func waitForDeviceMessage(t *testing.T, client *RealtimeClient, kind string) devicePeersMessage {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case payload := <-client.Send:
			var msg devicePeersMessage
			if err := json.Unmarshal(payload, &msg); err != nil {
				t.Fatalf("unmarshal %s: %v", payload, err)
			}
			if msg.Type == kind {
				return msg
			}
		case <-deadline:
			t.Fatalf("no %s message", kind)
			return devicePeersMessage{}
		}
	}
}

func assertNoDeviceMessage(t *testing.T, client *RealtimeClient, within time.Duration) {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case payload := <-client.Send:
			if strings.Contains(string(payload), `"type":"device.`) {
				t.Fatalf("unexpected device message: %s", payload)
			}
		case <-deadline:
			return
		}
	}
}

func peerByID(peers []DevicePeer, id string) (DevicePeer, bool) {
	for _, peer := range peers {
		if peer.ID == id {
			return peer, true
		}
	}
	return DevicePeer{}, false
}

func TestDeviceHelloPushesTheAccountsPeersToEveryConnection(t *testing.T) {
	database := openPresenceTestDatabase(t)
	owner, err := database.CreateUser(uniqueTestEmail("devices-owner"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := database.CreateUser(uniqueTestEmail("devices-stranger"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	service := NewRealtimeService(database, "")
	laptop := registeredClient(service, owner.ID, "")
	desktop := registeredClient(service, owner.ID, "")
	outsider := registeredClient(service, stranger.ID, "")

	service.HandleClientMessage(laptop, deviceHello(1, "192.168.1.20:41000", "[2001:db8::1]:41000", "127.0.0.1:41000",
		"0.0.0.0:1", "not an address", "192.168.1.20:41000", "[fe80::1%en0]:41000", "10.0.0.5:0"))
	for _, client := range []*RealtimeClient{laptop, desktop} {
		msg := waitForDeviceMessage(t, client, "device.peers")
		peer, found := peerByID(msg.Devices, deviceTestID(1))
		if len(msg.Devices) != 1 || !found || !peer.Online || peer.EndpointID != deviceTestEndpoint(1) || peer.Platform != "macos" {
			t.Fatalf("peers after the first hello = %#v", msg.Devices)
		}
		if strings.Join(peer.Addrs, " ") != "192.168.1.20:41000 [2001:db8::1]:41000" {
			t.Fatalf("addresses = %v, want the two reachable ones, once each", peer.Addrs)
		}
	}
	assertNoDeviceMessage(t, outsider, 200*time.Millisecond)

	service.HandleClientMessage(desktop, deviceHello(2, "192.168.1.30:42000"))
	msg := waitForDeviceMessage(t, laptop, "device.peers")
	if len(msg.Devices) != 2 {
		t.Fatalf("peers after the second hello = %#v", msg.Devices)
	}
	waitForDeviceMessage(t, desktop, "device.peers")

	service.HandleClientMessage(desktop, deviceHello(2, "192.168.1.30:42000"))
	assertNoDeviceMessage(t, laptop, 200*time.Millisecond)

	service.Unregister(laptop)
	msg = waitForDeviceMessage(t, desktop, "device.peers")
	gone, found := peerByID(msg.Devices, deviceTestID(1))
	if !found || gone.Online || len(gone.Addrs) != 0 {
		t.Fatalf("a dropped computer must stay listed, offline and without addresses: %#v", msg.Devices)
	}
	if here, _ := peerByID(msg.Devices, deviceTestID(2)); !here.Online || strings.Join(here.Addrs, " ") != "192.168.1.30:42000" {
		t.Fatalf("the connected computer = %#v", here)
	}

	stored, err := database.AccountDevices(context.Background(), owner.ID)
	if err != nil || len(stored) != 2 {
		t.Fatalf("stored devices = %#v, %v", stored, err)
	}
}

func TestDeviceHelloPastTheLimitIsRefused(t *testing.T) {
	database := openPresenceTestDatabase(t)
	user, err := database.CreateUser(uniqueTestEmail("devices-limit"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	none := int64(0)
	if err := database.SetAccountLimits(context.Background(), user.ID, db.AccountLimits{Devices: &none}); err != nil {
		t.Fatal(err)
	}
	service := NewRealtimeService(database, "")
	client := registeredClient(service, user.ID, "")

	service.HandleClientMessage(client, deviceHello(1, "192.168.1.20:41000"))
	msg := waitForDeviceMessage(t, client, "device.refused")
	if msg.Code != "device_limit_reached" || msg.DeviceID != deviceTestID(1) {
		t.Fatalf("refusal = %#v", msg)
	}
	assertNoDeviceMessage(t, client, 200*time.Millisecond)

	bad, _ := json.Marshal(map[string]any{"type": "device.hello", "device_id": "laptop", "name": "Laptop", "platform": "macos", "endpoint_id": deviceTestEndpoint(1)})
	service.HandleClientMessage(client, bad)
	if msg := waitForDeviceMessage(t, client, "device.refused"); msg.Code != "invalid_request" {
		t.Fatalf("invalid hello refusal = %#v", msg)
	}
}

func TestRelayAccessLetsInOnlyRegisteredComputersAndAsksForItsToken(t *testing.T) {
	database := openPresenceTestDatabase(t)
	user, err := database.CreateUser(uniqueTestEmail("devices-relay"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	registered := strings.Repeat("ab", 32)
	if _, err := database.HelloAccountDevice(context.Background(), user.ID, "", db.AccountDevice{
		ID: deviceTestID(0xab), Name: "Laptop", Platform: "linux", EndpointID: registered,
	}); err != nil {
		t.Fatal(err)
	}
	handler := IrohRelayAccess(database, "relay-token")
	ask := func(method, authorization, header, endpoint string) (int, string) {
		request := httptest.NewRequest(method, "/v1/relay-access", nil)
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		if header != "" {
			request.Header.Set(header, endpoint)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code, recorder.Body.String()
	}

	if code, body := ask(http.MethodPost, "Bearer relay-token", "X-Iroh-Endpoint-Id", registered); code != http.StatusOK || body != "true" {
		t.Fatalf("registered computer: %d %q", code, body)
	}
	if code, body := ask(http.MethodPost, "Bearer relay-token", "X-Iroh-NodeId", registered); code != http.StatusOK || body != "true" {
		t.Fatalf("registered computer by its older header: %d %q", code, body)
	}
	if code, body := ask(http.MethodPost, "Bearer relay-token", "X-Iroh-Endpoint-Id", strings.Repeat("cd", 32)); code != http.StatusOK || body != "false" {
		t.Fatalf("unknown computer: %d %q", code, body)
	}
	if code, body := ask(http.MethodPost, "Bearer relay-token", "", ""); code != http.StatusOK || body != "false" {
		t.Fatalf("no endpoint: %d %q", code, body)
	}
	for _, authorization := range []string{"", "Bearer wrong", "relay-token", "Basic relay-token"} {
		if code, body := ask(http.MethodPost, authorization, "X-Iroh-Endpoint-Id", registered); code != http.StatusUnauthorized || body == "true" {
			t.Fatalf("authorization %q: %d %q", authorization, code, body)
		}
	}
	if code, _ := ask(http.MethodGet, "Bearer relay-token", "X-Iroh-Endpoint-Id", registered); code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", code)
	}

	unset := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/relay-access", nil)
	request.Header.Set("X-Iroh-Endpoint-Id", registered)
	IrohRelayAccess(database, "").ServeHTTP(unset, request)
	if unset.Code != http.StatusNotFound {
		t.Fatalf("without a token the check is not there: %d", unset.Code)
	}
}

func TestDevicesListAndRemoveOverHTTP(t *testing.T) {
	database := openPresenceTestDatabase(t)
	user, err := database.CreateUser(uniqueTestEmail("devices-http"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := database.CreateUser(uniqueTestEmail("devices-http-stranger"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	session := func(userID, label string) (string, string) {
		sid := "sid-" + uniqueTestEmail(label)
		if err := database.CreateRefreshSession(ctx, security.HashToken(sid), security.HashToken("refresh-"+sid), userID, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		access, err := signer.Mint(userID, sid, "access", time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		return sid, access
	}
	laptopSID, _ := session(user.ID, "laptop")
	_, desktopAccess := session(user.ID, "desktop")
	_, strangerAccess := session(stranger.ID, "stranger")

	service := NewRealtimeService(database, "")
	service.SetIrohRelayURL("https://misty.example.com/v1/relay/")
	laptop := registeredClient(service, user.ID, security.SessionPublicID(laptopSID))
	desktop := registeredClient(service, user.ID, "")
	service.HandleClientMessage(laptop, deviceHello(1, "192.168.1.20:41000"))
	waitForDeviceMessage(t, desktop, "device.peers")

	router := chi.NewRouter()
	router.Get("/v1/me/devices", ListDevices(database, service))
	router.Delete("/v1/me/devices/{deviceID}", RemoveDevice(database, service))
	call := func(method, path, access string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, nil)
		if access != "" {
			request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: access})
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	if recorder := call(http.MethodGet, "/v1/me/devices", ""); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("signed out list: %d", recorder.Code)
	}
	listed := call(http.MethodGet, "/v1/me/devices", desktopAccess)
	var body struct {
		Devices      []DevicePeer `json:"devices"`
		IrohRelayURL string       `json:"iroh_relay_url"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &body); err != nil || listed.Code != http.StatusOK {
		t.Fatalf("list: %d %s", listed.Code, listed.Body.String())
	}
	if len(body.Devices) != 1 || !body.Devices[0].Online || body.IrohRelayURL != "https://misty.example.com/v1/relay/" {
		t.Fatalf("listed = %#v", body)
	}
	if strangerList := call(http.MethodGet, "/v1/me/devices", strangerAccess); strings.Contains(strangerList.Body.String(), deviceTestID(1)) {
		t.Fatalf("another account sees this account's computers: %s", strangerList.Body.String())
	}

	if recorder := call(http.MethodDelete, "/v1/me/devices/"+deviceTestID(1), strangerAccess); recorder.Code != http.StatusNotFound {
		t.Fatalf("another account removing this account's computer: %d", recorder.Code)
	}
	if recorder := call(http.MethodDelete, "/v1/me/devices/"+deviceTestID(1), desktopAccess); recorder.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", recorder.Code, recorder.Body.String())
	}
	if removed := waitForDeviceMessage(t, laptop, "device.removed"); removed.DeviceID != deviceTestID(1) {
		t.Fatalf("removed = %#v", removed)
	}
	if peers := waitForDeviceMessage(t, desktop, "device.peers"); len(peers.Devices) != 0 {
		t.Fatalf("peers after removal = %#v", peers.Devices)
	}
	sessions, err := database.AccountSessions(ctx, user.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, listedSession := range sessions {
		if listedSession.ID == security.SessionPublicID(laptopSID) {
			t.Fatal("the removed computer is still signed in")
		}
	}
	if len(sessions) != 1 {
		t.Fatalf("removing one computer signed out others: %#v", sessions)
	}
	if recorder := call(http.MethodDelete, "/v1/me/devices/"+deviceTestID(1), desktopAccess); recorder.Code != http.StatusNotFound {
		t.Fatalf("removing twice: %d", recorder.Code)
	}
}
