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
	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

type deviceMessage struct {
	Type     string `json:"type"`
	DeviceID string `json:"device_id"`
	Code     string `json:"code"`
}

func deviceHello(n int) []byte {
	payload, _ := json.Marshal(map[string]any{
		"type":      "device.hello",
		"device_id": deviceTestID(n),
		"name":      fmt.Sprintf("Computer %d", n),
		"platform":  "macos",
	})
	return payload
}

func deviceTestID(n int) string { return fmt.Sprintf("dev_%08x-0000-4000-8000-000000000000", n) }

func registeredClient(service *RealtimeService, userID, sessionID string) *RealtimeClient {
	client := &RealtimeClient{UserID: userID, SessionID: sessionID, Send: make(chan []byte, 64), Done: make(chan struct{})}
	service.Register(client)
	return client
}

func waitForDeviceMessage(t *testing.T, client *RealtimeClient, kind string) deviceMessage {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case payload := <-client.Send:
			var msg deviceMessage
			if err := json.Unmarshal(payload, &msg); err != nil {
				t.Fatalf("unmarshal %s: %v", payload, err)
			}
			if msg.Type == kind {
				return msg
			}
		case <-deadline:
			t.Fatalf("no %s message", kind)
			return deviceMessage{}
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

func TestDeviceHelloListsTheComputerOnlineForItsOwnAccount(t *testing.T) {
	database := openPresenceTestDatabase(t)
	owner, err := database.CreateUser(uniqueTestEmail("devices-owner"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := database.CreateUser(uniqueTestEmail("devices-stranger"), "password123")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	service := NewRealtimeService(database, "")
	laptop := registeredClient(service, owner.ID, "")
	desktop := registeredClient(service, owner.ID, "")
	outsider := registeredClient(service, stranger.ID, "")

	service.HandleClientMessage(laptop, deviceHello(1))
	peers, err := service.DevicePeers(ctx, owner.ID)
	peer, found := peerByID(peers, deviceTestID(1))
	if err != nil || len(peers) != 1 || !found || !peer.Online || peer.HostOnline || peer.Platform != "macos" {
		t.Fatalf("peers after the first hello = %#v, %v", peers, err)
	}
	assertNoDeviceMessage(t, desktop, 200*time.Millisecond)
	assertNoDeviceMessage(t, outsider, 200*time.Millisecond)
	if theirs, err := service.DevicePeers(ctx, stranger.ID); err != nil || len(theirs) != 0 {
		t.Fatalf("another account lists this account's computers: %#v, %v", theirs, err)
	}

	service.HandleClientMessage(desktop, deviceHello(2))
	if peers, err = service.DevicePeers(ctx, owner.ID); err != nil || len(peers) != 2 {
		t.Fatalf("peers after the second hello = %#v, %v", peers, err)
	}

	service.Unregister(laptop)
	deadline := time.Now().Add(5 * time.Second)
	for {
		peers, err = service.DevicePeers(ctx, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		gone, found := peerByID(peers, deviceTestID(1))
		if !found {
			t.Fatalf("a dropped computer must stay listed: %#v", peers)
		}
		if !gone.Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a dropped computer must read offline: %#v", peers)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if here, _ := peerByID(peers, deviceTestID(2)); !here.Online {
		t.Fatalf("the connected computer = %#v", here)
	}

	stored, err := database.AccountDevices(ctx, owner.ID)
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

	service.HandleClientMessage(client, deviceHello(1))
	msg := waitForDeviceMessage(t, client, "device.refused")
	if msg.Code != "device_limit_reached" || msg.DeviceID != deviceTestID(1) {
		t.Fatalf("refusal = %#v", msg)
	}
	assertNoDeviceMessage(t, client, 200*time.Millisecond)

	bad, _ := json.Marshal(map[string]any{"type": "device.hello", "device_id": "laptop", "name": "Laptop", "platform": "macos"})
	service.HandleClientMessage(client, bad)
	if msg := waitForDeviceMessage(t, client, "device.refused"); msg.Code != "invalid_request" {
		t.Fatalf("invalid hello refusal = %#v", msg)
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
	ctx := context.Background()
	laptopSession := testkit.NewBoundSession(t, database, user.ID, "laptop")
	laptopSID := laptopSession.SID
	desktopAccess := testkit.NewBoundSession(t, database, user.ID, "desktop")
	strangerAccess := testkit.NewBoundSession(t, database, stranger.ID, "stranger")

	service := NewRealtimeService(database, "")
	laptop := registeredClient(service, user.ID, security.SessionPublicID(laptopSID))
	desktop := registeredClient(service, user.ID, "")
	service.HandleClientMessage(laptop, deviceHello(1))

	router := chi.NewRouter()
	router.Use(accounts.SessionMiddleware)
	router.Get("/v1/me/devices", ListDevices(database, service))
	router.Delete("/v1/me/devices/{deviceID}", RemoveDevice(database, service))
	call := func(method, path string, session *testkit.BoundSession, bodyText ...string) *httptest.ResponseRecorder {
		var bodyReader *strings.Reader
		if len(bodyText) > 0 {
			bodyReader = strings.NewReader(bodyText[0])
		} else {
			bodyReader = strings.NewReader("")
		}
		request := httptest.NewRequest(method, path, bodyReader)
		if len(bodyText) > 0 {
			request.Header.Set("Content-Type", "application/json")
		}
		if session != nil {
			request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: session.Access})
			request.Header.Set("DPoP", session.Key.Proof(method, path, ""))
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}

	if recorder := call(http.MethodGet, "/v1/me/devices", nil); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("signed out list: %d", recorder.Code)
	}
	listed := call(http.MethodGet, "/v1/me/devices", &desktopAccess)
	var body struct {
		Devices []DevicePeer `json:"devices"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &body); err != nil || listed.Code != http.StatusOK {
		t.Fatalf("list: %d %s", listed.Code, listed.Body.String())
	}
	if len(body.Devices) != 1 || !body.Devices[0].Online {
		t.Fatalf("listed = %#v", body)
	}
	if strangerList := call(http.MethodGet, "/v1/me/devices", &strangerAccess); strings.Contains(strangerList.Body.String(), deviceTestID(1)) {
		t.Fatalf("another account sees this account's computers: %s", strangerList.Body.String())
	}

	if recorder := call(http.MethodDelete, "/v1/me/devices/"+deviceTestID(1), &desktopAccess); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("removing without password should require reauthentication: %d", recorder.Code)
	}
	if recorder := call(http.MethodDelete, "/v1/me/devices/"+deviceTestID(1), &strangerAccess, `{"password":"password123"}`); recorder.Code != http.StatusNotFound {
		t.Fatalf("another account removing this account's computer: %d", recorder.Code)
	}
	if recorder := call(http.MethodDelete, "/v1/me/devices/"+deviceTestID(1), &desktopAccess, `{"password":"password123"}`); recorder.Code != http.StatusOK {
		t.Fatalf("remove: %d %s", recorder.Code, recorder.Body.String())
	}
	if removed := waitForDeviceMessage(t, laptop, "device.removed"); removed.DeviceID != deviceTestID(1) {
		t.Fatalf("removed = %#v", removed)
	}
	if peers, err := service.DevicePeers(ctx, user.ID); err != nil || len(peers) != 0 {
		t.Fatalf("peers after removal = %#v, %v", peers, err)
	}
	assertNoDeviceMessage(t, desktop, 200*time.Millisecond)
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
	if recorder := call(http.MethodDelete, "/v1/me/devices/"+deviceTestID(1), &desktopAccess, `{"password":"password123"}`); recorder.Code != http.StatusNotFound {
		t.Fatalf("removing twice: %d", recorder.Code)
	}
}
