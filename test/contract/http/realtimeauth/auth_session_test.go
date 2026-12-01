package realtimeauth

import (
	"net/http"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func cookie(r apitest.Response, name string) *http.Cookie {
	for _, c := range r.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func withRefresh(p *apitest.Person, refresh *http.Cookie) *apitest.Person {
	other := *p
	other.Cookies = []*http.Cookie{refresh}
	return &other
}

func TestSignInRefusesBadInputAndWrongPasswords(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	guest := s.Anonymous()
	guest.Do(http.MethodPost, "/v1/login", "{").Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/login", map[string]string{"email": " ", "password": "x"}).Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": "wrong password here"}).Want(http.StatusUnauthorized)
	guest.Do(http.MethodPost, "/v1/login", map[string]string{"email": "nobody@journey.test", "password": apitest.Password}).Want(http.StatusUnauthorized)
	guest.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}, apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)
	guest.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}, apitest.Header{"Origin": "https://evil.example"}).Want(http.StatusForbidden)
	waiting := guest.Do(http.MethodPost, "/v1/login", map[string]any{"email": ana.Email, "password": apitest.Password, "waiting": true}).Want(http.StatusOK)
	if waiting.Map()["status"] != "confirmed" || cookie(waiting, "misty_session") != nil {
		t.Fatalf("a waiting sign-in opened a session: %v", waiting.Result().Cookies())
	}
}

func TestRepeatedWrongPasswordsLockOutThatAddressOnly(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	attacker := s.Anonymous()
	for i := 0; i < 10; i++ {
		attacker.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": "not the password"}).Want(http.StatusUnauthorized)
	}
	locked := attacker.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}).Want(http.StatusTooManyRequests)
	if locked.Header().Get("Retry-After") == "" {
		t.Fatal("a locked-out sign-in gave no Retry-After")
	}
	s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}).Want(http.StatusOK)
}

func TestAGoogleAccountIsToldToUseGoogle(t *testing.T) {
	s := apitest.Start(t)
	email := "googler_" + s.Person("x").Username + "@journey.test"
	if _, err := s.Database.GoogleUser(email, "google-subject-"+email); err != nil {
		t.Fatal(err)
	}
	got := s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": email, "password": apitest.Password}).Want(http.StatusConflict)
	if got.Map()["code"] != "use_google" {
		t.Fatalf("got %s", got.Body.String())
	}
	s.Anonymous().Do(http.MethodPost, "/v1/register", map[string]string{"username": "googler", "email": email, "password": apitest.Password}).Want(http.StatusConflict)
}

func TestAnEmailOffTheAllowedListCannotSignInOrRefresh(t *testing.T) {
	s := apitest.Start(t)
	ana, bo := s.Person("ana"), s.Person("bo")
	t.Setenv("MISTY_ALLOWED_EMAILS", ana.Email+", someone@else.test")
	s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}).Want(http.StatusOK)
	got := s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": bo.Email, "password": apitest.Password}).Want(http.StatusForbidden)
	if got.Map()["code"] != "email_not_allowed" {
		t.Fatalf("got %s", got.Body.String())
	}
	bo.Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusForbidden)
	ana.Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusNoContent)
}

func TestRefreshRotatesAndAnOldTokenRevokesTheSession(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	var first *http.Cookie
	for _, c := range ana.Cookies {
		if c.Name == "misty_refresh" {
			first = c
		}
	}
	if first == nil {
		t.Fatal("sign-in set no refresh cookie")
	}
	rotated := withRefresh(ana, first).Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusNoContent)
	second := cookie(rotated, "misty_refresh")
	if second == nil || second.Value == first.Value || cookie(rotated, "misty_session") == nil {
		t.Fatal("refresh did not rotate the tokens")
	}
	third := cookie(withRefresh(ana, second).Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusNoContent), "misty_refresh")

	withRefresh(ana, first).Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusUnauthorized)
	withRefresh(ana, third).Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, "/v1/realtime/tickets", nil).Want(http.StatusUnauthorized)
}

func TestRefreshRefusesMissingAndForgedTokens(t *testing.T) {
	s := apitest.Start(t)
	guest := s.Anonymous()
	guest.Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusUnauthorized)
	guest.Do(http.MethodPost, "/v1/auth/refresh", nil, apitest.Header{"Authorization": "Bearer forged.token.here"}).Want(http.StatusUnauthorized)
	forged := withRefresh(guest, &http.Cookie{Name: "misty_refresh", Value: "forged"})
	forged.Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusUnauthorized)
}

func TestBearerSignInAndRefreshAnswerInHeaders(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	desktop := apitest.Header{"Origin": "", "X-Misty-Token-Transport": "bearer"}
	signedIn := s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}, desktop).Want(http.StatusOK)
	access, refresh := signedIn.Header().Get("X-Misty-Access-Token"), signedIn.Header().Get("X-Misty-Refresh-Token")
	if access == "" || refresh == "" || len(signedIn.Result().Cookies()) != 0 {
		t.Fatalf("bearer sign-in answered in cookies: %v", signedIn.Header())
	}
	client := s.Anonymous()
	client.Bearer = access
	if client.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK).Map()["id"] != ana.ID {
		t.Fatal("the access token is someone else's")
	}
	client.Bearer = refresh
	rotated := client.Do(http.MethodPost, "/v1/auth/refresh", nil, desktop).Want(http.StatusNoContent)
	if rotated.Header().Get("X-Misty-Refresh-Token") == "" || rotated.Header().Get("X-Misty-Refresh-Token") == refresh {
		t.Fatal("bearer refresh did not rotate in headers")
	}
	client.Bearer = rotated.Header().Get("X-Misty-Access-Token")
	ended := client.Do(http.MethodPost, "/v1/logout", nil, desktop).Want(http.StatusOK)
	if ended.Header().Get("X-Misty-Session-Ended") != "1" {
		t.Fatal("bearer logout did not say the session ended")
	}
	client.Bearer = rotated.Header().Get("X-Misty-Refresh-Token")
	client.Do(http.MethodPost, "/v1/auth/refresh", nil, desktop).Want(http.StatusUnauthorized)
}

func TestLogoutEndsTheSessionAndClearsCookies(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	out := ana.Do(http.MethodPost, "/v1/logout", nil).Want(http.StatusOK)
	if c := cookie(out, "misty_session"); c == nil || c.MaxAge >= 0 {
		t.Fatal("logout left the session cookie")
	}
	ana.Do(http.MethodPost, "/v1/auth/refresh", nil).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, "/v1/me/account-proof", nil).Want(http.StatusUnauthorized)
	s.Anonymous().Do(http.MethodPost, "/v1/logout", nil).Want(http.StatusOK)
}

func TestMeAnswersOnlyTheSignedInPerson(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	s.Anonymous().Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)
	me := ana.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK).Map()
	if me["id"] != ana.ID || me["email"] != ana.Email || me["server_owner"] != false || me["devices_allowed"] != true {
		t.Fatalf("me %v", me)
	}
	ana.Do(http.MethodPut, "/v1/me/username", map[string]string{"username": "renamed_" + ana.Username}).Want(http.StatusOK)
	ana.Do(http.MethodPut, "/v1/me/username", map[string]string{"username": "!!"}).Want(http.StatusBadRequest)
	bo := s.Person("bo")
	bo.Do(http.MethodPut, "/v1/me/username", map[string]string{"username": "renamed_" + ana.Username}).Want(http.StatusConflict)
	s.Anonymous().Do(http.MethodPut, "/v1/me/username", map[string]string{"username": "x"}).Want(http.StatusUnauthorized)
}
