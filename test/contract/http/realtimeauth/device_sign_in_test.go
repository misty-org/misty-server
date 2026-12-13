package realtimeauth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type deviceRequest struct {
	ID       string `json:"id"`
	UserCode string `json:"user_code"`
	device   *apitest.Person
}

func startDeviceSignIn(t *testing.T, s *apitest.Server, name string) deviceRequest {
	t.Helper()
	out := deviceRequest{device: s.Anonymous()}
	out.device.Do(http.MethodPost, "/v1/auth/device", map[string]string{"name": name}).Want(http.StatusCreated).Decode(&out)
	if out.ID == "" || len(out.UserCode) != 9 {
		t.Fatalf("device request %+v", out)
	}
	return out
}

func waitDevice(t *testing.T, request deviceRequest) (string, map[string]any) {
	t.Helper()
	response := request.device.Do(http.MethodGet, "/v1/auth/device/"+request.ID, nil).Want(http.StatusOK)
	event, data := "", map[string]any{}
	for _, line := range strings.Split(response.Body.String(), "\n") {
		if value, ok := strings.CutPrefix(line, "event: "); ok {
			event = value
		}
		if value, ok := strings.CutPrefix(line, "data: "); ok {
			_ = json.Unmarshal([]byte(value), &data)
		}
	}
	return event, data
}

func wrongCode(code string) string {
	last := code[len(code)-1]
	replacement := byte('B')
	if last == 'B' {
		replacement = 'C'
	}
	return code[:len(code)-1] + string(replacement)
}

func TestAnApprovedDeviceSignInDeliversOneWorkingSession(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	request := startDeviceSignIn(t, s, "Kitchen laptop")

	s.Anonymous().Do(http.MethodGet, "/v1/auth/device/lookup?code="+request.UserCode, nil).Want(http.StatusUnauthorized)
	looked := ana.Do(http.MethodGet, "/v1/auth/device/lookup?code="+strings.ToLower(request.UserCode), nil).Want(http.StatusOK).Map()
	if looked["name"] != "Kitchen laptop" {
		t.Fatalf("lookup %v", looked)
	}
	s.Anonymous().Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": request.UserCode}).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": request.UserCode}).Want(http.StatusNoContent)
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": request.UserCode}).Want(http.StatusNotFound)

	s.Anonymous().Do(http.MethodGet, "/v1/auth/device/"+request.ID, nil).Want(http.StatusUnauthorized)
	event, session := waitDevice(t, request)
	if event != "approved" || session["access_token"] == nil || session["refresh_token"] == nil {
		t.Fatalf("wait gave %s %v", event, session)
	}
	device := request.device
	device.Token, _ = session["access_token"].(string)
	if device.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK).Map()["id"] != ana.ID {
		t.Fatal("the device signed in as someone else")
	}
	device.Token, _ = session["refresh_token"].(string)
	device.Do(http.MethodPost, "/v1/auth/refresh", nil, apitest.Header{"Origin": "", "X-Misty-Token-Transport": "bearer"}).Want(http.StatusNoContent)

	s.Anonymous().Do(http.MethodGet, "/v1/auth/device/"+request.ID, nil).Want(http.StatusNotFound)
}

func TestDeviceSignInRefusesBadInput(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	guest := s.Anonymous()
	guest.Do(http.MethodPost, "/v1/auth/device", map[string]string{"name": "   "}).Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/auth/device", map[string]string{"name": strings.Repeat("n", 500)}).Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/auth/device", "{").Want(http.StatusBadRequest)
	guest.Do(http.MethodGet, "/v1/auth/device/not-an-id", nil).Want(http.StatusNotFound)
	guest.Do(http.MethodGet, "/v1/auth/device/dsi_"+strings.Repeat("A", 43), nil).Want(http.StatusNotFound)
	ana.Do(http.MethodGet, "/v1/auth/device/lookup?code=1234", nil).Want(http.StatusBadRequest)
	ana.Do(http.MethodGet, "/v1/auth/device/lookup?code=BCDF-GHJK", nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": "!!"}).Want(http.StatusBadRequest)
	ana.Do(http.MethodPost, "/v1/auth/device/refuse", "{").Want(http.StatusBadRequest)
}

func TestARefusedDeviceSignInEndsTheWait(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	request := startDeviceSignIn(t, s, "Unknown laptop")
	ana.Do(http.MethodPost, "/v1/auth/device/refuse", map[string]string{"user_code": request.UserCode}).Want(http.StatusNoContent)
	if event, _ := waitDevice(t, request); event != "refused" {
		t.Fatalf("event %q", event)
	}
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": request.UserCode}).Want(http.StatusNotFound)
}

func TestGuessingTheCodeTooOftenRefusesTheRequest(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	request := startDeviceSignIn(t, s, "Guessed laptop")
	for i := 0; i < 5; i++ {
		ana.Do(http.MethodGet, "/v1/auth/device/lookup?code="+wrongCode(request.UserCode), nil).Want(http.StatusNotFound)
	}
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": request.UserCode}).Want(http.StatusNotFound)
	if event, _ := waitDevice(t, request); event != "refused" {
		t.Fatalf("event %q", event)
	}
}

func TestAnExpiredDeviceCodeCannotBeUsed(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	request := startDeviceSignIn(t, s, "Slow laptop")
	service(t, s, `UPDATE device_sign_in_requests SET created_at=now()-interval '5 minutes', expires_at=now()-interval '1 second' WHERE name='Slow laptop'`)
	ana.Do(http.MethodGet, "/v1/auth/device/lookup?code="+request.UserCode, nil).Want(http.StatusNotFound)
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": request.UserCode}).Want(http.StatusNotFound)
	if event, _ := waitDevice(t, request); event != "expired" {
		t.Fatalf("event %q", event)
	}
}

func TestAnApprovalForASuspendedAccountDeliversNoSession(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	request := startDeviceSignIn(t, s, "Suspended laptop")
	ana.Do(http.MethodPost, "/v1/auth/device/approve", map[string]string{"user_code": request.UserCode}).Want(http.StatusNoContent)
	if err := s.Database.SuspendAccount(context.Background(), ana.ID); err != nil {
		t.Fatal(err)
	}
	event, data := waitDevice(t, request)
	if event != "refused" || data["access_token"] != nil {
		t.Fatalf("event %q %v", event, data)
	}
}
