package people

import (
	"context"
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type session struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Current bool   `json:"current"`
}

func sessionsOf(p *apitest.Person) []session {
	var list struct {
		Sessions []session `json:"sessions"`
	}
	p.Do(http.MethodGet, "/v1/me/sessions", nil).Want(http.StatusOK).Decode(&list)
	return list.Sessions
}

func currentSession(t *testing.T, p *apitest.Person) string {
	t.Helper()
	for _, s := range sessionsOf(p) {
		if s.Current {
			return s.ID
		}
	}
	t.Fatal("no session is marked current")
	return ""
}

func stillSignedIn(p *apitest.Person) bool {
	return p.Do(http.MethodPost, "/v1/me/web-handoff", nil).Code == http.StatusOK
}

func TestSettingsRoundTrip(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	ana.Do(http.MethodGet, "/v1/me/settings", nil).Want(http.StatusOK)
	want := map[string]bool{"email_updates_enabled": true, "analytics_enabled": false, "error_reporting_enabled": true}
	ana.Do(http.MethodPut, "/v1/me/settings", want).Want(http.StatusOK)
	got := ana.Do(http.MethodGet, "/v1/me/settings", nil).Want(http.StatusOK).Map()
	for name, value := range want {
		if got[name] != value {
			t.Fatalf("%s = %v, want %v", name, got[name], value)
		}
	}
	ana.Do(http.MethodPut, "/v1/me/settings", "{broken").Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodGet, "/v1/me/settings", nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPut, "/v1/me/settings", want).Want(http.StatusUnauthorized)
}

func TestSigningOutAnotherSessionEndsItButNotThisOne(t *testing.T) {
	s := apitest.Start(t)
	desk := s.Person("ana")
	laptop := signInAgain(t, desk, "Laptop")
	list := sessionsOf(desk)
	if len(list) != 2 {
		t.Fatalf("two sign-ins list %d sessions", len(list))
	}
	other := currentSession(t, laptop)
	if other == currentSession(t, desk) {
		t.Fatal("both sign-ins share one session")
	}
	stranger := s.Person("ben")
	stranger.Do(http.MethodDelete, "/v1/me/sessions/"+other, nil).Want(http.StatusNotFound)
	if !stillSignedIn(laptop) {
		t.Fatal("a stranger signed ana's laptop out")
	}
	desk.Do(http.MethodDelete, "/v1/me/sessions/"+other, nil).Want(http.StatusNoContent)
	if stillSignedIn(laptop) {
		t.Fatal("the signed-out laptop still works")
	}
	if !stillSignedIn(desk) {
		t.Fatal("signing out another session ended this one")
	}
	desk.Do(http.MethodDelete, "/v1/me/sessions/"+other, nil).Want(http.StatusNotFound)
	own := desk.Do(http.MethodDelete, "/v1/me/sessions/"+currentSession(t, desk), nil).Want(http.StatusNoContent)
	if len(own.Result().Cookies()) == 0 {
		t.Fatal("signing out this session did not clear its cookies")
	}
	s.Anonymous().Do(http.MethodGet, "/v1/me/sessions", nil).Want(http.StatusUnauthorized)
}

func TestRemovingADeviceSignsItOut(t *testing.T) {
	t.Setenv("IROH_RELAY_URL", "https://relay.journey.test/v1/relay/")
	s := apitest.Start(t)
	desk := s.Person("ana")
	laptop := signInAgain(t, desk, "Laptop")
	device := db.AccountDevice{ID: "dev_11111111-2222-3333-4444-555555555555", Name: "Laptop", Platform: "macos",
		EndpointID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	if _, err := s.Database.HelloAccountDevice(context.Background(), desk.ID, currentSession(t, laptop), device); err != nil {
		t.Fatal(err)
	}
	var devices struct {
		Relay   string `json:"iroh_relay_url"`
		Devices []struct {
			ID     string `json:"id"`
			Online bool   `json:"online"`
		} `json:"devices"`
	}
	desk.Do(http.MethodGet, "/v1/me/devices", nil).Want(http.StatusOK).Decode(&devices)
	if devices.Relay != "https://relay.journey.test/v1/relay/" || len(devices.Devices) != 1 || devices.Devices[0].ID != device.ID || devices.Devices[0].Online {
		t.Fatalf("devices %+v", devices.Devices)
	}
	ben := s.Person("ben")
	ben.Do(http.MethodDelete, "/v1/me/devices/"+device.ID, nil).Want(http.StatusNotFound)
	desk.Do(http.MethodDelete, "/v1/me/devices/"+device.ID, nil).Want(http.StatusNoContent)
	if stillSignedIn(laptop) {
		t.Fatal("the removed device is still signed in")
	}
	desk.Do(http.MethodDelete, "/v1/me/devices/"+device.ID, nil).Want(http.StatusNotFound)
	s.Anonymous().Do(http.MethodGet, "/v1/me/devices", nil).Want(http.StatusUnauthorized)
}

func TestChangingThePasswordNeedsTheCurrentOneAndSignsOutOtherSessions(t *testing.T) {
	s := apitest.Start(t)
	desk := s.Person("ana")
	laptop := signInAgain(t, desk, "Laptop")
	next := "a new password, still long!"
	desk.Do(http.MethodPut, "/v1/me/password", map[string]string{"current_password": "not the password", "new_password": next}).Want(http.StatusUnauthorized)
	desk.Do(http.MethodPut, "/v1/me/password", map[string]string{"current_password": apitest.Password}).Want(http.StatusBadRequest)
	desk.Do(http.MethodPut, "/v1/me/password", "{").Want(http.StatusBadRequest)
	for _, weak := range []string{"short!", "NO LOWER CASE 123!", "nospecialcharacters1"} {
		desk.Do(http.MethodPut, "/v1/me/password", map[string]string{"current_password": apitest.Password, "new_password": weak}).Want(http.StatusBadRequest)
	}
	if !stillSignedIn(laptop) {
		t.Fatal("a refused change signed the laptop out")
	}
	desk.Do(http.MethodPut, "/v1/me/password", map[string]string{"current_password": apitest.Password, "new_password": next}).Want(http.StatusOK)
	if stillSignedIn(laptop) {
		t.Fatal("the other session survived a password change")
	}
	if !stillSignedIn(desk) {
		t.Fatal("the session that changed the password was signed out")
	}
	s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": desk.Email, "password": apitest.Password}).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": desk.Email, "password": next}).Want(http.StatusOK)
	desk.Do(http.MethodPut, "/v1/me/password", map[string]string{"reset_token": "not-a-token", "new_password": "another one, long enough"}).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPut, "/v1/me/password", map[string]string{"current_password": next, "new_password": "whatever it is!"}).Want(http.StatusUnauthorized)
}

func TestRepeatedWrongPasswordsLockPasswordChangesOut(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	for i := 0; i < 10; i++ {
		ana.Do(http.MethodPut, "/v1/me/password", map[string]string{"current_password": "wrong", "new_password": "a fine new password!"}).Want(http.StatusUnauthorized)
	}
	locked := ana.Do(http.MethodPut, "/v1/me/password", map[string]string{"current_password": apitest.Password, "new_password": "a fine new password!"})
	locked.Want(http.StatusTooManyRequests)
	if locked.Header().Get("Retry-After") == "" {
		t.Fatal("a lockout gives no Retry-After")
	}
}

func TestAnInviteCodeNamesWhoInvited(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	code := ana.Do(http.MethodGet, "/v1/me/invite-code", nil).Want(http.StatusOK).Map()["code"].(string)
	if again := ana.Do(http.MethodGet, "/v1/me/invite-code", nil).Want(http.StatusOK).Map()["code"]; again != code {
		t.Fatalf("the invite code changed from %q to %v", code, again)
	}
	visitor := s.Anonymous()
	if name := visitor.Do(http.MethodGet, "/v1/invites/"+code, nil).Want(http.StatusOK).Map()["name"]; name != ana.Username {
		t.Fatalf("the invite names %v", name)
	}
	visitor.Do(http.MethodGet, "/v1/invites/nosuchcode", nil).Want(http.StatusNotFound)
	visitor.Do(http.MethodGet, "/v1/me/invite-code", nil).Want(http.StatusUnauthorized)
}

func TestAWebHandoffCodeSignsInOnceAsTheSamePerson(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	code := ana.Do(http.MethodPost, "/v1/me/web-handoff", nil).Want(http.StatusOK).Map()["code"].(string)
	browser := s.Anonymous()
	signed := browser.Do(http.MethodPost, "/v1/auth/web-handoff", map[string]string{"code": code}).Want(http.StatusOK)
	browser.Cookies = signed.Result().Cookies()
	if len(browser.Cookies) == 0 {
		t.Fatal("redeeming the handoff set no session")
	}
	browser.Do(http.MethodGet, "/v1/me/settings", nil).Want(http.StatusOK)
	s.Anonymous().Do(http.MethodPost, "/v1/auth/web-handoff", map[string]string{"code": code}).Want(http.StatusGone)
	s.Anonymous().Do(http.MethodPost, "/v1/auth/web-handoff", map[string]string{"code": ""}).Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodPost, "/v1/auth/web-handoff", "{").Want(http.StatusBadRequest)
	long := make([]byte, 300)
	for i := range long {
		long[i] = 'c'
	}
	s.Anonymous().Do(http.MethodPost, "/v1/auth/web-handoff", map[string]string{"code": string(long)}).Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodPost, "/v1/me/web-handoff", nil).Want(http.StatusUnauthorized)
}
