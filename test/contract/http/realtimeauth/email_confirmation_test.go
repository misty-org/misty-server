package realtimeauth

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func mailjet(t *testing.T) {
	t.Helper()
	t.Setenv("MAILJET_API_KEY", "key")
	t.Setenv("MAILJET_SECRET_KEY", "secret")
	t.Setenv("MAILJET_FROM_EMAIL", "hello@example.com")
	t.Setenv("MISTY_WEBSITE_URL", "https://site.example")
	t.Setenv("MISTY_OPEN_SIGNUP", "1")
}

func confirmationToken(t *testing.T, s *apitest.Server, email string) string {
	t.Helper()
	var link string
	err := s.Database.Conn.QueryRowContext(context.Background(),
		`SELECT link FROM email_outbox WHERE kind='confirm_email' AND recipient=$1 ORDER BY created_at DESC LIMIT 1`, email).Scan(&link)
	if err != nil {
		t.Fatal(err)
	}
	_, token, found := strings.Cut(link, "&token=")
	if !found || token == "" {
		t.Fatalf("link %q", link)
	}
	return token
}

func TestASignUpWaitsForItsEmailBeforeItSignsIn(t *testing.T) {
	mailjet(t)
	u := newSignup(t)
	held := u.register("held").Want(http.StatusAccepted)
	if held.Map()["status"] != "confirm_email" || cookie(held, "misty_session") != nil {
		t.Fatalf("held %s", held.Body.String())
	}
	u.s.Anonymous().Do(http.MethodPost, "/v1/register",
		map[string]string{"username": "!!", "email": u.email("bad"), "password": apitest.Password}).Want(http.StatusBadRequest)

	login := func(password string, waiting bool) apitest.Response {
		return u.s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]any{"email": u.email("held"), "password": password, "waiting": waiting})
	}
	if got := login(apitest.Password, false).Want(http.StatusForbidden).Map(); got["code"] != "email_not_confirmed" {
		t.Fatalf("unconfirmed sign-in %v", got)
	}
	login(apitest.Password, true).Want(http.StatusAccepted)
	login("not the password at all", false).Want(http.StatusUnauthorized)

	token := confirmationToken(t, u.s, u.email("held"))
	guest := u.s.Anonymous()
	if got := guest.Do(http.MethodPost, "/v1/auth/confirm-email/sign-in", map[string]string{"token": token, "password": "wrong password here"}).Want(http.StatusForbidden).Map(); got["code"] != "wrong_password" {
		t.Fatalf("wrong password %v", got)
	}
	signedIn := guest.Do(http.MethodPost, "/v1/auth/confirm-email/sign-in", map[string]string{"token": token, "password": apitest.Password}).Want(http.StatusOK)
	if signedIn.Map()["email"] != u.email("held") || cookie(signedIn, "misty_session") == nil {
		t.Fatalf("confirmed %s", signedIn.Body.String())
	}
	guest.Do(http.MethodPost, "/v1/auth/confirm-email/sign-in", map[string]string{"token": token, "password": apitest.Password}).Want(http.StatusBadRequest)
	login(apitest.Password, false).Want(http.StatusOK)
}

func TestConfirmingOnTheWebsiteRedirectsWithTheResult(t *testing.T) {
	mailjet(t)
	u := newSignup(t)
	u.register("site").Want(http.StatusAccepted)
	token := confirmationToken(t, u.s, u.email("site"))
	form := func(password string) string {
		response := u.s.Anonymous().Do(http.MethodPost, "/v1/auth/confirm-email", "token="+token+"&password="+strings.ReplaceAll(password, " ", "+"),
			apitest.Header{"Content-Type": "application/x-www-form-urlencoded", "X-Misty-CSRF": ""}).Want(http.StatusSeeOther)
		return response.Header().Get("Location")
	}
	if location := form("wrong password here"); location != "https://site.example/confirm-email?result=wrong_password" {
		t.Fatalf("location %q", location)
	}
	if location := form(apitest.Password); location != "https://site.example/confirm-email?result=confirmed" {
		t.Fatalf("location %q", location)
	}
}

func TestWithMailTheOperatorEmailsKeysAndClosingNotices(t *testing.T) {
	mailjet(t)
	s, operator := operatorServer(t)
	ana := s.Person("ana")
	created := accountOf(operator.Do(http.MethodPost, "/operator/v1/accounts", map[string]any{"email": "mailed_" + ana.Username + "@operator.test"}).Want(http.StatusCreated))
	if created["emailed"] != true {
		t.Fatalf("created %v", created)
	}
	operator.Do(http.MethodPost, "/operator/v1/accounts/"+ana.ID+"/close", map[string]any{"delete_after_days": 3}).Want(http.StatusOK)
	operator.Do(http.MethodPost, "/operator/v1/accounts/"+ana.ID+"/resume", nil).Want(http.StatusOK)
}
