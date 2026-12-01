package realtimeauth

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/oauth2"

	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

func googleServer(t *testing.T) *apitest.Server {
	t.Helper()
	t.Setenv("GOOGLE_CLIENT_ID", "client-id.apps.googleusercontent.com")
	t.Setenv("GOOGLE_CLIENT_SECRET", "client-secret")
	t.Setenv("MISTY_PUBLIC_API_URL", "http://localhost:8080/v1")
	return apitest.Start(t)
}

type googleFlow struct {
	state, token string
}

func beginGoogle(t *testing.T, p *apitest.Person, body map[string]any) googleFlow {
	t.Helper()
	got := p.Do(http.MethodPost, "/v1/auth/google", body).Want(http.StatusCreated).Map()
	launch, err := url.Parse(got["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(launch.Path, "/auth/google/start") {
		t.Fatalf("launch %v", launch)
	}
	return googleFlow{state: launch.Query().Get("state"), token: got["flow_token"].(string)}
}

func startGoogle(t *testing.T, p *apitest.Person, flow googleFlow, query string) *http.Cookie {
	t.Helper()
	started := p.Do(http.MethodGet, "/v1/auth/google/start?state="+url.QueryEscape(flow.state)+query, nil).Want(http.StatusSeeOther)
	if location := started.Header().Get("Location"); !strings.HasPrefix(location, "https://accounts.google.com/") || !strings.Contains(location, "code_challenge=") {
		t.Fatalf("start went to %q", location)
	}
	bound := cookie(started, "misty_google_sign_in")
	if bound == nil {
		t.Fatal("start bound no cookie")
	}
	return bound
}

func callback(p *apitest.Person, bound *http.Cookie, query string) apitest.Response {
	other := *p
	other.Cookies = nil
	if bound != nil {
		other.Cookies = []*http.Cookie{bound}
	}
	return other.Do(http.MethodGet, "/v1/auth/google/callback?"+query, nil)
}

func googleAnswered(t *testing.T, s *apitest.Server, flow googleFlow, userID, code string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Database.AdvanceGoogleSignInFlow(ctx, security.HashToken(flow.state), "started", "exchanging"); err != nil {
		t.Fatal(err)
	}
	if err := s.Database.FinishGoogleSignInFlow(ctx, security.HashToken(flow.state), userID, "", security.HashToken(code)); err != nil {
		t.Fatal(err)
	}
}

func TestGoogleSignInSaysItIsOffWhenNotConfigured(t *testing.T) {
	s := apitest.Start(t)
	guest := s.Anonymous()
	if got := guest.Do(http.MethodGet, "/v1/auth/google", nil).Want(http.StatusOK).Map(); got["enabled"] != false {
		t.Fatalf("got %v", got)
	}
	guest.Do(http.MethodPost, "/v1/auth/google", map[string]any{}).Want(http.StatusServiceUnavailable)
	guest.Do(http.MethodGet, "/v1/auth/google/start?state=x", nil).Want(http.StatusServiceUnavailable)
	guest.Do(http.MethodGet, "/v1/auth/google/callback?state=x", nil).Want(http.StatusServiceUnavailable)
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": "x"}).Want(http.StatusServiceUnavailable)
}

func TestGoogleStartAndCallbackRefuseUnboundState(t *testing.T) {
	s := googleServer(t)
	guest := s.Anonymous()
	if got := guest.Do(http.MethodGet, "/v1/auth/google", nil).Want(http.StatusOK).Map(); got["enabled"] != true {
		t.Fatalf("got %v", got)
	}
	guest.Do(http.MethodPost, "/v1/auth/google", map[string]any{}, apitest.Header{"X-Misty-CSRF": ""}).Want(http.StatusForbidden)
	guest.Do(http.MethodGet, "/v1/auth/google/start", nil).Want(http.StatusBadRequest)
	guest.Do(http.MethodGet, "/v1/auth/google/start?state=a&state=b", nil).Want(http.StatusBadRequest)
	guest.Do(http.MethodGet, "/v1/auth/google/start?state=unknown", nil).Want(http.StatusBadRequest)

	flow := beginGoogle(t, guest, map[string]any{})
	bound := startGoogle(t, guest, flow, "")
	guest.Do(http.MethodGet, "/v1/auth/google/start?state="+url.QueryEscape(flow.state), nil).Want(http.StatusBadRequest)

	callback(guest, nil, "state="+url.QueryEscape(flow.state)).Want(http.StatusBadRequest)
	callback(guest, &http.Cookie{Name: "misty_google_sign_in", Value: "someone-else"}, "state="+url.QueryEscape(flow.state)).Want(http.StatusBadRequest)
	callback(guest, bound, "").Want(http.StatusBadRequest)

	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": flow.token}).Want(http.StatusAccepted)
}

func TestACancelledGoogleSignInIsReportedToTheApp(t *testing.T) {
	s := googleServer(t)
	guest := s.Anonymous()
	flow := beginGoogle(t, guest, map[string]any{})
	bound := startGoogle(t, guest, flow, "")
	page := callback(guest, bound, "state="+url.QueryEscape(flow.state)+"&error=access_denied").Want(http.StatusBadRequest)
	if !strings.Contains(page.Body.String(), "cancelled") {
		t.Fatalf("page %s", page.Body.String())
	}
	callback(guest, bound, "state="+url.QueryEscape(flow.state)+"&error=access_denied").Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": flow.token}).Want(http.StatusConflict)
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": flow.token}).Want(http.StatusGone)
}

func TestAWebsiteGoogleSignInThatFailsReturnsToTheWebsite(t *testing.T) {
	s := googleServer(t)
	guest := s.Anonymous()
	flow := beginGoogle(t, guest, map[string]any{"website": true})
	bound := startGoogle(t, guest, flow, "&to=website")
	back := callback(guest, bound, "state="+url.QueryEscape(flow.state)).Want(http.StatusSeeOther)
	if location := back.Header().Get("Location"); !strings.Contains(location, "/signin#google_error=google_sign_in_failed") {
		t.Fatalf("location %q", location)
	}
}

func TestGoogleCompletionNeedsTheCodeShownInTheBrowser(t *testing.T) {
	s := googleServer(t)
	email := "g_" + s.Person("seed").Username + "@journey.test"
	user, err := s.Database.GoogleUser(email, "subject-"+email)
	if err != nil {
		t.Fatal(err)
	}
	guest := s.Anonymous()
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": ""}).Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": "x", "completion_code": "not!valid"}).Want(http.StatusBadRequest)
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": "unknown"}).Want(http.StatusGone)
	guest.Do(http.MethodPost, "/v1/auth/google/complete", "{").Want(http.StatusBadRequest)

	flow := beginGoogle(t, guest, map[string]any{})
	startGoogle(t, guest, flow, "")
	googleAnswered(t, s, flow, user.ID, "ABCDE23456")
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": flow.token}).Want(http.StatusAccepted)
	signedIn := guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": flow.token, "completion_code": "abcde-23456"}).Want(http.StatusOK)
	if signedIn.Map()["user_id"] != user.ID || cookie(signedIn, "misty_session") == nil {
		t.Fatalf("complete %s", signedIn.Body.String())
	}
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": flow.token, "completion_code": "ABCDE23456"}).Want(http.StatusGone)

	wrong := beginGoogle(t, guest, map[string]any{})
	startGoogle(t, guest, wrong, "")
	googleAnswered(t, s, wrong, user.ID, "ABCDE23456")
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": wrong.token, "completion_code": "ZZZZZ22222"}).Want(http.StatusGone)
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": wrong.token, "completion_code": "ABCDE23456"}).Want(http.StatusGone)
}

func TestGoogleReauthenticationIsOnlyForTheSameGoogleAccount(t *testing.T) {
	s := googleServer(t)
	ana := s.Person("ana")
	s.Anonymous().Do(http.MethodPost, "/v1/auth/google", map[string]any{"reauthenticate": true}).Want(http.StatusUnauthorized)
	ana.Do(http.MethodPost, "/v1/auth/google", map[string]any{"reauthenticate": true}).Want(http.StatusForbidden)

	email := "g_" + ana.Username + "@journey.test"
	googler, err := s.Database.GoogleUser(email, "subject-"+email)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Database.GoogleUser("o"+email, "subject-o"+email)
	if err != nil {
		t.Fatal(err)
	}
	signedIn := s.Anonymous()
	signedIn.Bearer = bearerFor(t, s, googler.ID)

	flow := beginGoogle(t, signedIn, map[string]any{"reauthenticate": true})
	startGoogle(t, signedIn, flow, "")
	googleAnswered(t, s, flow, googler.ID, "ABCDE23456")
	got := signedIn.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": flow.token, "completion_code": "ABCDE23456"}).Want(http.StatusOK)
	if got.Map()["reauthentication_token"] == "" {
		t.Fatalf("reauthentication %s", got.Body.String())
	}

	mismatch := beginGoogle(t, signedIn, map[string]any{"reauthenticate": true})
	startGoogle(t, signedIn, mismatch, "")
	googleAnswered(t, s, mismatch, other.ID, "ABCDE23456")
	signedIn.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": mismatch.token, "completion_code": "ABCDE23456"}).Want(http.StatusForbidden)

	passwordUser := beginGoogle(t, signedIn, map[string]any{})
	startGoogle(t, signedIn, passwordUser, "")
	googleAnswered(t, s, passwordUser, ana.ID, "ABCDE23456")
	signedIn.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": passwordUser.token, "completion_code": "ABCDE23456"}).Want(http.StatusUnauthorized)
}

type googleTokenEndpoint struct{ idToken string }

func (g googleTokenEndpoint) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "oauth2.googleapis.com" {
		return nil, fmt.Errorf("unexpected request to %s", r.URL)
	}
	body := `{"access_token":"access","token_type":"Bearer","expires_in":3600,"id_token":"` + g.idToken + `"}`
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestAGoogleTokenNotSignedByGoogleSignsNobodyIn(t *testing.T) {
	s := googleServer(t)
	guest := s.Anonymous()
	flow := beginGoogle(t, guest, map[string]any{})
	bound := startGoogle(t, guest, flow, "")
	forged, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": "https://accounts.google.com", "aud": "client-id.apps.googleusercontent.com", "sub": "forged",
		"email": "victim@journey.test", "email_verified": true, "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte("not google"))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: googleTokenEndpoint{idToken: forged}}
	request := httptest.NewRequest(http.MethodGet, "/v1/auth/google/callback?state="+url.QueryEscape(flow.state)+"&code=from-google", nil)
	request = request.WithContext(context.WithValue(request.Context(), oauth2.HTTPClient, client))
	request.RemoteAddr = guest.Address
	request.AddCookie(bound)
	recorder := httptest.NewRecorder()
	s.Router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("callback %d %s", recorder.Code, recorder.Body.String())
	}
	guest.Do(http.MethodPost, "/v1/auth/google/complete", map[string]any{"flow_token": flow.token}).Want(http.StatusConflict)
}
