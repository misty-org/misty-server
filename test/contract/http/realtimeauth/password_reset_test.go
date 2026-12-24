package realtimeauth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

const newPassword = "a brand new passphrase"

var websiteForm = apitest.Header{"Content-Type": "application/x-www-form-urlencoded", "X-Misty-CSRF": "", "Origin": "https://mistysys.com"}

func forgot(s *apitest.Server, email string) apitest.Response {
	return s.Anonymous().Do(http.MethodPost, "/v1/auth/forgot-password", map[string]string{"email": email})
}

func reset(s *apitest.Server, token, password string) apitest.Response {
	return s.Anonymous().Do(http.MethodPost, "/v1/auth/reset-password", map[string]string{"token": token, "password": password})
}

func signIn(s *apitest.Server, email, password string) apitest.Response {
	return s.Anonymous().Do(http.MethodPost, "/v1/login", map[string]string{"email": email, "password": password})
}

func resetEmail(t *testing.T, s *apitest.Server, email string) (kind, link string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var stored sql.NullString
		err := s.Database.Conn.QueryRowContext(context.Background(),
			`SELECT kind,link FROM email_outbox WHERE recipient=$1 AND kind LIKE 'password_reset%' AND state='pending'`, email).Scan(&kind, &stored)
		if err == nil {
			return kind, stored.String
		}
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
	}
	t.Fatal("no password reset email was queued")
	return "", ""
}

func resetToken(t *testing.T, s *apitest.Server, email string) string {
	t.Helper()
	kind, link := resetEmail(t, s, email)
	token, found := strings.CutPrefix(link, "http://localhost:5174/reset-password#server=api.misty.test&token=")
	if kind != "password_reset" || !found || token == "" {
		t.Fatalf("%s link %q", kind, link)
	}
	return token
}

func askedToken(t *testing.T, s *apitest.Server, email string) string {
	t.Helper()
	forgot(s, email).Want(http.StatusAccepted)
	return resetToken(t, s, email)
}

func TestAForgottenPasswordIsReplacedFromTheEmailedLink(t *testing.T) {
	mailjet(t)
	live := startLive(t)
	s := live.Server
	ana := s.Person("ana")
	ana.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK)

	token := askedToken(t, s, ana.Email)
	done := reset(s, token, newPassword).Want(http.StatusOK)
	if done.Map()["status"] != "reset" || len(done.Result().Cookies()) != 0 {
		t.Fatalf("reset = %s, cookies %v", done.Body.String(), done.Result().Cookies())
	}
	var sessions int
	if err := s.Database.Conn.QueryRow(`SELECT count(*) FROM sessions WHERE user_id=$1`, ana.ID).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("%d sessions outlived the reset: %v", sessions, err)
	}
	for deadline := time.Now().Add(5 * time.Second); ana.Do(http.MethodGet, "/v1/me", nil).Code != http.StatusUnauthorized; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a session's access token still works after the reset")
		}
	}
	signIn(s, ana.Email, apitest.Password).Want(http.StatusUnauthorized)
	signIn(s, ana.Email, newPassword).Want(http.StatusOK)

	if again := reset(s, token, "yet another passphrase").Want(http.StatusBadRequest).Map(); again["code"] != "expired" {
		t.Fatalf("a used link = %v", again)
	}
	signIn(s, ana.Email, newPassword).Want(http.StatusOK)
}

func TestAnUnknownEmailGetsTheSameAnswerAndNoEmail(t *testing.T) {
	mailjet(t)
	s := apitest.Start(t)
	ana := s.Person("ana")
	google, err := s.Database.GoogleUser("google_"+ana.Email, "subject-"+ana.Username)
	if err != nil {
		t.Fatal(err)
	}
	unknown := forgot(s, "nobody_"+ana.Email)
	for _, known := range []apitest.Response{forgot(s, ana.Email), forgot(s, google.Email)} {
		if known.Code != http.StatusAccepted || unknown.Code != known.Code || unknown.Body.String() != known.Body.String() {
			t.Fatalf("known %d %s, unknown %d %s", known.Code, known.Body, unknown.Code, unknown.Body)
		}
	}
	resetEmail(t, s, ana.Email)
	resetEmail(t, s, google.Email)
	var sent int
	if err := s.Database.Conn.QueryRow(`SELECT count(*) FROM email_outbox WHERE recipient=$1`, "nobody_"+ana.Email).Scan(&sent); err != nil || sent != 0 {
		t.Fatalf("an unknown address was sent %d emails: %v", sent, err)
	}
	s.Anonymous().Do(http.MethodPost, "/v1/auth/forgot-password", map[string]string{"email": "  "}).Want(http.StatusBadRequest)
	s.Anonymous().Do(http.MethodPost, "/v1/auth/forgot-password", map[string]string{"email": ana.Email}, apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)
}

func TestAResetForAGoogleAccountSaysToUseGoogle(t *testing.T) {
	mailjet(t)
	s := apitest.Start(t)
	email := "google_" + s.Person("seed").Email
	user, err := s.Database.GoogleUser(email, "subject-"+email)
	if err != nil {
		t.Fatal(err)
	}
	forgot(s, email).Want(http.StatusAccepted)
	if kind, link := resetEmail(t, s, email); kind != "password_reset_google" || link != "" {
		t.Fatalf("%s with link %q", kind, link)
	}
	var tokens int
	if err := s.Database.Conn.QueryRow(`SELECT count(*) FROM password_reset_tokens WHERE user_id=$1`, user.ID).Scan(&tokens); err != nil || tokens != 0 {
		t.Fatalf("a Google account got %d reset tokens: %v", tokens, err)
	}
}

func TestAServerWithoutEmailSaysItsOperatorResetsPasswords(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	for _, email := range []string{ana.Email, "nobody_" + ana.Email} {
		got := forgot(s, email).Want(http.StatusForbidden).Map()
		if message, _ := got["message"].(string); got["code"] != "password_reset_unavailable" || !strings.Contains(message, "whoever runs it") {
			t.Fatalf("got %v", got)
		}
	}
	var sent int
	if err := s.Database.Conn.QueryRow(`SELECT count(*) FROM email_outbox WHERE recipient=$1`, ana.Email).Scan(&sent); err != nil || sent != 0 {
		t.Fatalf("%d emails queued: %v", sent, err)
	}
}

func TestAnExpiredResetLinkChangesNothing(t *testing.T) {
	mailjet(t)
	s := apitest.Start(t)
	ana := s.Person("ana")
	token := askedToken(t, s, ana.Email)
	if _, err := s.Database.Conn.Exec(`UPDATE password_reset_tokens SET expires_at=now()-interval '1 second' WHERE user_id=$1`, ana.ID); err != nil {
		t.Fatal(err)
	}
	if got := reset(s, token, newPassword).Want(http.StatusBadRequest).Map(); got["code"] != "expired" {
		t.Fatalf("got %v", got)
	}
	ana.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK)
	signIn(s, ana.Email, newPassword).Want(http.StatusUnauthorized)
	signIn(s, ana.Email, apitest.Password).Want(http.StatusOK)
}

func TestAWeakPasswordKeepsTheResetLink(t *testing.T) {
	mailjet(t)
	s := apitest.Start(t)
	ana := s.Person("ana")
	token := askedToken(t, s, ana.Email)
	if got := reset(s, token, "short").Want(http.StatusBadRequest).Map(); got["code"] != "weak_password" {
		t.Fatalf("got %v", got)
	}
	reset(s, token, newPassword).Want(http.StatusOK)
}

func TestTheWebsiteFormGoesBackWithTheResult(t *testing.T) {
	mailjet(t)
	s := apitest.Start(t)
	ana := s.Person("ana")
	token := askedToken(t, s, ana.Email)
	submit := func(password string) string {
		form := url.Values{"token": {token}, "password": {password}}.Encode()
		return s.Anonymous().Do(http.MethodPost, "/v1/auth/reset-password", form, websiteForm).Want(http.StatusSeeOther).Header().Get("Location")
	}
	for _, step := range [][2]string{{"short", "weak_password"}, {newPassword, "reset"}, {newPassword, "expired"}} {
		if location := submit(step[0]); location != "http://localhost:5174/reset-password?result="+step[1] {
			t.Fatalf("location %q, want %s", location, step[1])
		}
	}
	signIn(s, ana.Email, newPassword).Want(http.StatusOK)
}

func TestAResetStillLeavesTheSecondFactorToAnswer(t *testing.T) {
	mailjet(t)
	s := apitest.Start(t)
	ana := s.Person("ana")
	secret, _ := ana.Do(http.MethodPost, "/v1/me/second-factor", map[string]string{"password": apitest.Password}).Want(http.StatusOK).Map()["secret"].(string)
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ana.Do(http.MethodPost, "/v1/me/second-factor/confirm", map[string]string{"code": code}).Want(http.StatusOK)

	reset(s, askedToken(t, s, ana.Email), newPassword).Want(http.StatusOK)
	asked := signIn(s, ana.Email, newPassword).Want(http.StatusUnauthorized)
	if asked.Map()["code"] != "second_factor_required" || cookie(asked, "misty_session") != nil {
		t.Fatalf("sign-in after the reset = %s", asked.Body.String())
	}
}

func TestResetsAreCappedAndClearTheSignInCap(t *testing.T) {
	mailjet(t)
	s := apitest.Start(t)
	ana := s.Person("ana")
	token := askedToken(t, s, ana.Email)
	same := s.Anonymous()
	for range 10 {
		same.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": "not the password"}).Want(http.StatusUnauthorized)
	}
	same.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": newPassword}).Want(http.StatusTooManyRequests)
	same.Do(http.MethodPost, "/v1/auth/reset-password", map[string]string{"token": token, "password": newPassword}).Want(http.StatusOK)
	same.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": newPassword}).Want(http.StatusOK)

	guesser := s.Anonymous()
	for range 10 {
		guesser.Do(http.MethodPost, "/v1/auth/reset-password", map[string]string{"token": "no-such-token", "password": newPassword}).Want(http.StatusBadRequest)
	}
	guesser.Do(http.MethodPost, "/v1/auth/reset-password", map[string]string{"token": "no-such-token", "password": newPassword}).Want(http.StatusTooManyRequests)

	stranger := map[string]string{"email": "nobody_" + ana.Email}
	for range 3 {
		asker := s.Anonymous()
		for range 10 {
			asker.Do(http.MethodPost, "/v1/auth/forgot-password", stranger).Want(http.StatusAccepted)
		}
	}
	capped := s.Anonymous().Do(http.MethodPost, "/v1/auth/forgot-password", stranger).Want(http.StatusTooManyRequests)
	if !strings.Contains(capped.Body.String(), "too many password resets") {
		t.Fatalf("capped = %s", capped.Body.String())
	}
}
