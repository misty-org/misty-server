package realtimeauth

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func statusOf(userID, status string) func(message) bool {
	return func(m message) bool {
		body, _ := m["status"].(map[string]any)
		return m.kind() == "status" && body["user_id"] == userID && body["status"] == status
	}
}

func TestStatusFollowsTheConnectionAndChoiceForSpaceMatesOnly(t *testing.T) {
	l := startLive(t)
	ana, bo, cy := l.Person("ana"), l.Person("bo"), l.Person("cy")
	shared := ana.Space("Shared")
	ana.Invite(shared, bo)
	boS := l.connect(t, bo)
	cyS := l.connect(t, cy)

	anaS := l.connect(t, ana)
	boS.until(statusOf(ana.ID, "online"))

	anaS.send(map[string]any{"type": "activity", "idle": true})
	boS.until(statusOf(ana.ID, "idle"))
	anaS.send(map[string]any{"type": "activity", "idle": false})
	boS.until(statusOf(ana.ID, "online"))

	ana.Do(http.MethodPut, "/v1/me/status", map[string]any{"chosen": "dnd", "custom_text": "Heads down", "custom_emoji": "🎧"}).Want(http.StatusOK)
	got, _ := boS.until(statusOf(ana.ID, "dnd"))
	if body, _ := got["status"].(map[string]any); body["custom_text"] != "Heads down" {
		t.Fatalf("status %v", got)
	}
	anaS.waitType("status.mine")

	var listed struct {
		Statuses []map[string]any `json:"statuses"`
	}
	bo.Do(http.MethodGet, "/v1/statuses", nil).Want(http.StatusOK).Decode(&listed)
	found := false
	for _, status := range listed.Statuses {
		if status["user_id"] == ana.ID {
			found = status["status"] == "dnd"
		}
	}
	if !found {
		t.Fatalf("bo's statuses miss ana: %v", listed)
	}
	cy.Do(http.MethodGet, "/v1/statuses", nil).Want(http.StatusOK).Decode(&listed)
	for _, status := range listed.Statuses {
		if status["user_id"] == ana.ID {
			t.Fatalf("a stranger sees ana's status: %v", listed)
		}
	}
	none(t, cyS.flush(), func(m message) bool {
		body, _ := m["status"].(map[string]any)
		return m.kind() == "status" && body["user_id"] == ana.ID
	}, "a stranger received ana's status")

	ana.Do(http.MethodPut, "/v1/me/status", map[string]any{"chosen": "invisible"}).Want(http.StatusOK)
	boS.until(statusOf(ana.ID, "offline"))
	ana.Do(http.MethodPut, "/v1/me/status", map[string]any{"chosen": "online"}).Want(http.StatusOK)
	boS.until(statusOf(ana.ID, "online"))
	_ = anaS.conn.Close()
	boS.until(statusOf(ana.ID, "offline"))
}

func profileOf(userID string) func(message) bool {
	return func(m message) bool {
		body, _ := m["profile"].(map[string]any)
		return m.kind() == "profile" && body["user_id"] == userID
	}
}

func TestAProfileChangeReachesSpaceMatesAndTheOwner(t *testing.T) {
	l := startLive(t)
	ana, bo := l.Person("ana"), l.Person("bo")
	shared := ana.Space("Shared")
	ana.Invite(shared, bo)
	anaS, boS := l.connect(t, ana), l.connect(t, bo)
	ana.Do(http.MethodPut, "/v1/me/avatar/decoration", map[string]any{"outline": "#88aaff"}).Want(http.StatusOK)
	boS.until(profileOf(ana.ID))
	anaS.until(profileOf(ana.ID))
}

func deviceID(n int) string { return fmt.Sprintf("dev_%08x-0000-4000-8000-000000000000", n) }

func endpoint(n int) string { return strings.Repeat(fmt.Sprintf("%02x", n), 32) }

func TestADeviceHelloListsTheComputerOnlineForItsOwnAccount(t *testing.T) {
	l := startLive(t)
	ana, bo := l.Person("ana"), l.Person("bo")
	first, second := l.connect(t, ana), l.connect(t, ana)
	boS := l.connect(t, bo)

	first.send(map[string]any{"type": "device.hello", "device_id": deviceID(9), "name": "Laptop", "platform": "macos",
		"endpoint_id": endpoint(9)})
	if refused := first.waitType("device.refused"); refused.text("code") != "device_mismatch" {
		t.Fatalf("a session claimed another computer: %v", refused)
	}
	first.send(map[string]any{"type": "device.hello", "device_id": ana.Device, "name": "Laptop", "platform": "macOS",
		"endpoint_id": endpoint(1)})
	isDevice := func(m message) bool { return strings.HasPrefix(m.kind(), "device.") }
	none(t, first.flush(), isDevice, "the computer's own hello was answered")
	none(t, second.flush(), isDevice, "ana's other connection was told about the computer")
	none(t, boS.flush(), isDevice, "another account saw ana's computers")

	var listed struct {
		Devices []map[string]any `json:"devices"`
	}
	ana.Do(http.MethodGet, "/v1/me/devices", nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Devices) != 1 || listed.Devices[0]["online"] != true {
		t.Fatalf("devices %v", listed)
	}
	bo.Do(http.MethodGet, "/v1/me/devices", nil).Want(http.StatusOK).Decode(&listed)
	if len(listed.Devices) != 0 {
		t.Fatalf("bo lists ana's devices: %v", listed)
	}
	bo.Do(http.MethodDelete, "/v1/me/devices/"+ana.Device, map[string]string{"password": apitest.Password}).Want(http.StatusNotFound)
	l.Anonymous().Do(http.MethodGet, "/v1/me/devices", nil).Want(http.StatusUnauthorized)

	first.send(map[string]any{"type": "device.hello", "device_id": "not a device", "endpoint_id": "zz"})
	refused := first.waitType("device.refused")
	if refused.text("code") != "invalid_request" {
		t.Fatalf("refused %v", refused)
	}

	ana.Do(http.MethodDelete, "/v1/me/devices/"+ana.Device, map[string]string{"password": apitest.Password}).Want(http.StatusOK)
	if !first.closed() {
		t.Fatal("the removed computer's connection stayed signed in")
	}
}

func TestADeviceHelloPastTheAccountsLimitIsRefused(t *testing.T) {
	t.Setenv("MISTY_OPERATOR_TOKEN", "operator-secret-for-tests")
	l := startLive(t)
	ana := l.Person("ana")
	operator := l.Anonymous()
	operator.Bearer = "operator-secret-for-tests"
	operator.Do(http.MethodPatch, "/operator/v1/accounts/"+ana.ID, map[string]any{"limits": map[string]any{"devices": 1}}).Want(http.StatusOK)
	first, second := l.connect(t, ana), l.connect(t, ana.SignInAgain(deviceID(2)))
	first.send(map[string]any{"type": "device.hello", "device_id": ana.Device, "name": "One", "platform": "macos", "endpoint_id": endpoint(1)})
	first.flush()
	second.send(map[string]any{"type": "device.hello", "device_id": deviceID(2), "name": "Two", "platform": "macos", "endpoint_id": endpoint(2)})
	refused := second.waitType("device.refused")
	if refused.text("code") != "device_limit_reached" {
		t.Fatalf("refused %v", refused)
	}
}
