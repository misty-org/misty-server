package realtimeauth

import (
	"net/http"
	"strings"
	"testing"

	"github.com/misty-org/misty-server/test/testkit/apitest"
)

type signup struct {
	s   *apitest.Server
	tag string
}

func newSignup(t *testing.T) *signup {
	s := apitest.Start(t)
	return &signup{s: s, tag: strings.TrimPrefix(s.Person("seed").Username, "seed_")}
}

func (u *signup) email(name string) string { return name + "_" + u.tag + "@signup.test" }

func (u *signup) username(name string) string { return name + "_" + u.tag }

func (u *signup) register(name string, headers ...apitest.Header) apitest.Response {
	return u.s.Anonymous().Do(http.MethodPost, "/v1/register",
		map[string]string{"username": u.username(name), "email": u.email(name), "password": apitest.Password}, headers...)
}

func TestRegistrationRefusesIncompleteOrWeakSignUps(t *testing.T) {
	u := newSignup(t)
	t.Setenv("MISTY_OPEN_SIGNUP", "on")
	guest := u.s.Anonymous()
	guest.Do(http.MethodPost, "/v1/register", "{").Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/register", map[string]string{"username": "x", "email": "x@signup.test"}).Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/register", map[string]string{"username": "x", "email": "   ", "password": apitest.Password}).Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/register", map[string]string{"username": u.username("weak"), "email": u.email("weak"), "password": "short"}).Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/register", map[string]string{"username": "!bad name!", "email": u.email("badname"), "password": apitest.Password}).Want(http.StatusBadRequest)
	u.register("nocsrf", apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)
}

func TestAnInvitationOnlyServerTurnsAwayStrangers(t *testing.T) {
	u := newSignup(t)
	got := u.register("stranger").Want(http.StatusForbidden)
	if got.Map()["code"] != "registration_closed" {
		t.Fatalf("got %s", got.Body.String())
	}
}

func TestSomeoneInvitedByEmailMayRegister(t *testing.T) {
	u := newSignup(t)
	ana := u.s.Person("ana")
	space := ana.Space("Club")
	ana.Do(http.MethodPost, "/v1/spaces/"+space+"/invitations", map[string]string{"email": u.email("guest")}, apitest.Key()).Want(http.StatusCreated)
	created := u.register("guest").Want(http.StatusCreated).Map()
	if created["email"] != u.email("guest") || created["provider"] != "misty" {
		t.Fatalf("created %v", created)
	}
}

func TestOpenSignupCreatesAnAccountWithTheSignupLimits(t *testing.T) {
	u := newSignup(t)
	t.Setenv("MISTY_OPEN_SIGNUP", "on")
	t.Setenv("MISTY_SIGNUP_LIMITS", `{"spaces": 2, "devices": 0}`)
	person := u.s.Anonymous()
	response := person.Do(http.MethodPost, "/v1/register",
		map[string]string{"username": u.username("open"), "email": u.email("open"), "password": apitest.Password}).Want(http.StatusCreated)
	if cookie(response, "misty_session") == nil {
		t.Fatal("sign-up opened no session")
	}
	person.Cookies = response.Result().Cookies()
	if me := person.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK).Map(); me["devices_allowed"] != false {
		t.Fatalf("signup limits not applied: %v", me)
	}

	u.register("open").Want(http.StatusConflict)
	u.s.Anonymous().Do(http.MethodPost, "/v1/register", map[string]string{"username": u.username("open"), "email": u.email("other"), "password": apitest.Password}).Want(http.StatusConflict)
}

func TestBrokenSignupLimitsFailTheSignUp(t *testing.T) {
	u := newSignup(t)
	t.Setenv("MISTY_OPEN_SIGNUP", "on")
	t.Setenv("MISTY_SIGNUP_LIMITS", `{"wings": 2}`)
	u.register("broken").Want(http.StatusInternalServerError)
}

func TestWithoutOpenSignupOnlyTheInvitedRegister(t *testing.T) {
	u := newSignup(t)
	t.Setenv("MISTY_OPEN_SIGNUP", "off")
	got := u.register("uninvited").Want(http.StatusForbidden)
	if got.Map()["code"] != "registration_closed" {
		t.Fatalf("got %s", got.Body.String())
	}
}

func TestTheServerOwnersEmailMustUseGoogle(t *testing.T) {
	u := newSignup(t)
	t.Setenv("MISTY_OWNER_EMAIL", u.email("owner"))
	t.Setenv("MISTY_OPEN_SIGNUP", "on")
	got := u.register("owner").Want(http.StatusConflict)
	if got.Map()["code"] != "use_google" {
		t.Fatalf("got %s", got.Body.String())
	}
}

func TestEmailConfirmationRefusesUnknownTokens(t *testing.T) {
	u := newSignup(t)
	guest := u.s.Anonymous()
	got := guest.Do(http.MethodPost, "/v1/auth/confirm-email/sign-in", map[string]string{"token": "no-such-token", "password": apitest.Password}).Want(http.StatusBadRequest)
	if got.Map()["code"] != "expired" {
		t.Fatalf("got %s", got.Body.String())
	}
	guest.Do(http.MethodPost, "/v1/auth/confirm-email/sign-in", "{").Want(http.StatusBadRequest)
	form := guest.Do(http.MethodPost, "/v1/auth/confirm-email", "token=no-such-token&password=x",
		apitest.Header{"Content-Type": "application/x-www-form-urlencoded"}).Want(http.StatusSeeOther)
	if location := form.Header().Get("Location"); !strings.Contains(location, "result=expired") {
		t.Fatalf("location %q", location)
	}
}
