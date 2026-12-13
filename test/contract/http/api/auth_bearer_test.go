package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/accounts"
	"github.com/misty-org/misty-server/internal/platform/db"
	. "github.com/misty-org/misty-server/internal/platform/httpapi"
	"github.com/misty-org/misty-server/internal/platform/security"
	"github.com/misty-org/misty-server/test/testkit"
)

type boundFixture struct {
	database        *db.Database
	email, password string
	userID          string
	access, refresh string
	key             *testkit.ProofKey
}

const boundFixturePassword = "correct-horse-battery"

func newBoundFixture(t *testing.T) *boundFixture {
	t.Helper()
	database := openPresenceTestDatabase(t)
	email := uniqueTestEmail("bound")
	user, err := database.CreateUser(email, boundFixturePassword)
	if err != nil {
		t.Fatal(err)
	}
	session := testkit.NewBoundSession(t, database, user.ID, "test")
	return &boundFixture{database: database, email: email, password: boundFixturePassword, userID: user.ID,
		access: session.Access, refresh: session.Refresh, key: session.Key}
}

func boundRequest(method, path, token string, key *testkit.ProofKey) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "DPoP "+token)
	}
	if key != nil {
		r.Header.Set("DPoP", key.Proof(method, path, token))
	}
	return r
}

func refreshRequest(token string, key *testkit.ProofKey) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	r.Header.Set("Authorization", "DPoP "+token)
	if key != nil {
		r.Header.Set("DPoP", key.Proof(http.MethodPost, "/v1/auth/refresh", ""))
	}
	r.Header.Set(TokenTransportHeader, "bearer")
	return r
}

func noTokenHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	for _, name := range []string{AccessTokenHeader, RefreshTokenHeader} {
		if w.Header().Get(name) != "" {
			t.Fatalf("%s was readable by this client", name)
		}
	}
}

func TestSessionAcceptsABoundAccessToken(t *testing.T) {
	f := newBoundFixture(t)
	r := boundRequest(http.MethodGet, "/v1/me", f.access, f.key)
	if user, err := accounts.SessionUserID(r); err != nil || user != f.userID {
		t.Fatalf("bound access = %q %v, want %q", user, err, f.userID)
	}
	if accounts.SessionID(boundRequest(http.MethodGet, "/v1/me", f.access, f.key)) == "" {
		t.Fatal("a bound session has no session id")
	}
}

func TestSessionRefusesEveryOtherPresentation(t *testing.T) {
	f := newBoundFixture(t)
	bearer := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	bearer.Header.Set("Authorization", "Bearer "+f.access)
	bearer.Header.Set("DPoP", f.key.Proof(http.MethodGet, "/v1/me", f.access))
	noProof := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	noProof.Header.Set("Authorization", "DPoP "+f.access)
	otherKey := boundRequest(http.MethodGet, "/v1/me", f.access, testkit.NewProofKey())
	otherMethod := boundRequest(http.MethodGet, "/v1/me", f.access, nil)
	otherMethod.Header.Set("DPoP", f.key.Proof(http.MethodPost, "/v1/me", f.access))
	otherPath := boundRequest(http.MethodGet, "/v1/me", f.access, nil)
	otherPath.Header.Set("DPoP", f.key.Proof(http.MethodGet, "/v1/me/sessions", f.access))
	otherToken := boundRequest(http.MethodGet, "/v1/me", f.access, nil)
	otherToken.Header.Set("DPoP", f.key.Proof(http.MethodGet, "/v1/me", f.refresh))
	cookieWithoutProof := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	cookieWithoutProof.AddCookie(&http.Cookie{Name: SessionCookieName, Value: f.access})
	for name, r := range map[string]*http.Request{
		"refresh token": boundRequest(http.MethodGet, "/v1/me", f.refresh, f.key),
		"garbage":       boundRequest(http.MethodGet, "/v1/me", "not-a-jwt", f.key),
		"bearer":        bearer, "no proof": noProof, "another key": otherKey, "another method": otherMethod,
		"another address": otherPath, "another token": otherToken, "a cookie with no proof": cookieWithoutProof,
	} {
		if user, err := accounts.SessionUserID(r); err != nil || user != "" {
			t.Fatalf("%s signed in as %q: %v", name, user, err)
		}
		if accounts.SessionID(r) != "" {
			t.Fatalf("%s has a session id", name)
		}
	}
}

func TestACookieSessionNeedsOnlyTheKey(t *testing.T) {
	f := newBoundFixture(t)
	r := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	r.AddCookie(&http.Cookie{Name: SessionCookieName, Value: f.access})
	r.Header.Set("DPoP", f.key.Proof(http.MethodGet, "/v1/me", ""))
	if user, err := accounts.SessionUserID(r); err != nil || user != f.userID {
		t.Fatalf("cookie with a proof = %q %v", user, err)
	}
}

func TestBoundRefreshRotatesAndAnswersInHeaders(t *testing.T) {
	f := newBoundFixture(t)
	w := httptest.NewRecorder()
	RefreshSession(f.database)(w, refreshRequest(f.refresh, f.key))
	if w.Code != http.StatusNoContent {
		t.Fatalf("refresh = %d %s", w.Code, w.Body.String())
	}
	access, refresh := w.Header().Get(AccessTokenHeader), w.Header().Get(RefreshTokenHeader)
	if access == "" || refresh == "" || refresh == f.refresh {
		t.Fatalf("tokens not rotated into headers: %q %q", access, refresh)
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("a header refresh set cookies")
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("tokens were cacheable")
	}
	if user, _ := accounts.SessionUserID(boundRequest(http.MethodGet, "/v1/me", access, f.key)); user != f.userID {
		t.Fatal("the rotated access token doesn't sign in")
	}
	next := httptest.NewRecorder()
	RefreshSession(f.database)(next, refreshRequest(refresh, f.key))
	if next.Code != http.StatusNoContent || next.Header().Get(RefreshTokenHeader) == "" {
		t.Fatalf("the rotated refresh token was refused: %d", next.Code)
	}
}

func TestRefreshNeedsTheSessionsKey(t *testing.T) {
	f := newBoundFixture(t)
	missing := httptest.NewRecorder()
	RefreshSession(f.database)(missing, refreshRequest(f.refresh, nil))
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), "dpop_required") {
		t.Fatalf("refresh with no proof = %d %s", missing.Code, missing.Body.String())
	}
	stolen := httptest.NewRecorder()
	RefreshSession(f.database)(stolen, refreshRequest(f.refresh, testkit.NewProofKey()))
	if stolen.Code != http.StatusUnauthorized || !strings.Contains(stolen.Header().Get("WWW-Authenticate"), "invalid_dpop_proof") {
		t.Fatalf("refresh with another key = %d %v", stolen.Code, stolen.Header())
	}
	bearer := refreshRequest(f.refresh, f.key)
	bearer.Header.Set("Authorization", "Bearer "+f.refresh)
	downgraded := httptest.NewRecorder()
	RefreshSession(f.database)(downgraded, bearer)
	if downgraded.Code != http.StatusUnauthorized {
		t.Fatalf("refresh as bearer = %d", downgraded.Code)
	}
	ok := httptest.NewRecorder()
	RefreshSession(f.database)(ok, refreshRequest(f.refresh, f.key))
	if ok.Code != http.StatusNoContent {
		t.Fatalf("a refused attempt ended the session: %d", ok.Code)
	}
}

func TestRefreshRefusesAnAccessToken(t *testing.T) {
	f := newBoundFixture(t)
	w := httptest.NewRecorder()
	RefreshSession(f.database)(w, refreshRequest(f.access, f.key))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("refresh with an access token = %d", w.Code)
	}
	noTokenHeaders(t, w)
	if w.Header().Get(SessionEndedHeader) != "1" {
		t.Fatal("the client wasn't told its session ended")
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("a header client was sent cookies")
	}
}

func TestReusedRefreshTokenEndsTheSession(t *testing.T) {
	f := newBoundFixture(t)
	first := httptest.NewRecorder()
	RefreshSession(f.database)(first, refreshRequest(f.refresh, f.key))
	if first.Code != http.StatusNoContent {
		t.Fatalf("first refresh = %d", first.Code)
	}
	rotatedAccess := first.Header().Get(AccessTokenHeader)
	if err := f.database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE sessions SET refresh_rotated_at=$2 WHERE user_id=$1`,
			f.userID, time.Now().Add(-db.RefreshRotationGrace-time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	replay := httptest.NewRecorder()
	RefreshSession(f.database)(replay, refreshRequest(f.refresh, f.key))
	if replay.Code != http.StatusUnauthorized {
		t.Fatalf("replayed refresh = %d", replay.Code)
	}
	noTokenHeaders(t, replay)
	after := httptest.NewRecorder()
	RefreshSession(f.database)(after, refreshRequest(first.Header().Get(RefreshTokenHeader), f.key))
	if after.Code != http.StatusUnauthorized {
		t.Fatalf("refresh after a replay = %d", after.Code)
	}
	if user, _ := accounts.SessionUserID(boundRequest(http.MethodGet, "/v1/me", rotatedAccess, f.key)); user != "" {
		t.Fatal("an access token of the ended session still signs in")
	}
	sessions, err := f.database.AccountSessions(context.Background(), f.userID, "")
	if err != nil || len(sessions) != 0 {
		t.Fatalf("sessions after reuse = %#v, %v", sessions, err)
	}
}

func TestCookieRefreshNeverAnswersInHeaders(t *testing.T) {
	f := newBoundFixture(t)
	r := httptest.NewRequest(http.MethodPost, "/v1/auth/refresh", nil)
	r.Header.Set(TokenTransportHeader, "bearer")
	r.Header.Set("DPoP", f.key.Proof(http.MethodPost, "/v1/auth/refresh", ""))
	r.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: f.refresh})
	w := httptest.NewRecorder()
	RefreshSession(f.database)(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("cookie refresh = %d %s", w.Code, w.Body.String())
	}
	noTokenHeaders(t, w)
	if len(w.Result().Cookies()) != 2 {
		t.Fatalf("cookie refresh set %d cookies", len(w.Result().Cookies()))
	}
}

func TestHeaderRefreshFromAPageStaysInCookies(t *testing.T) {
	f := newBoundFixture(t)
	r := refreshRequest(f.refresh, f.key)
	r.Header.Set("Origin", "https://misty.test")
	w := httptest.NewRecorder()
	RefreshSession(f.database)(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("refresh = %d", w.Code)
	}
	noTokenHeaders(t, w)
}

func signInFixture(f *boundFixture, origin string, transport bool, key *testkit.ProofKey) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"email": f.email, "password": f.password})
	r := httptest.NewRequest(http.MethodPost, "/v1/login", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if transport {
		r.Header.Set(TokenTransportHeader, "bearer")
	}
	if key != nil {
		r.Header.Set("DPoP", key.Proof(http.MethodPost, "/v1/login", ""))
	}
	w := httptest.NewRecorder()
	Login(f.database)(w, r)
	return w
}

func TestSignInWithTheTransportHeaderAnswersInHeaders(t *testing.T) {
	f := newBoundFixture(t)
	key := testkit.NewProofKey()
	w := signInFixture(f, "", true, key)
	if w.Code != http.StatusOK {
		t.Fatalf("sign-in = %d %s", w.Code, w.Body.String())
	}
	access := w.Header().Get(AccessTokenHeader)
	if access == "" || w.Header().Get(RefreshTokenHeader) == "" {
		t.Fatal("no tokens in the headers")
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("a desktop sign-in set cookies")
	}
	if strings.Contains(w.Body.String(), access) {
		t.Fatal("a token reached the body")
	}
	signer, err := security.SessionSignerFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	claims, err := signer.Verify(access, "access")
	if err != nil || claims.JKT() != key.Thumbprint() {
		t.Fatalf("the session is not bound to the sign-in key: %#v %v", claims, err)
	}
}

func TestSignInNeedsAProof(t *testing.T) {
	f := newBoundFixture(t)
	w := signInFixture(f, "", true, nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "dpop_required") {
		t.Fatalf("sign-in with no proof = %d %s", w.Code, w.Body.String())
	}
	noTokenHeaders(t, w)
}

func TestSignInFromAPageNeverAnswersInHeaders(t *testing.T) {
	f := newBoundFixture(t)
	w := signInFixture(f, "https://misty.test", true, testkit.NewProofKey())
	if w.Code != http.StatusOK {
		t.Fatalf("sign-in = %d %s", w.Code, w.Body.String())
	}
	noTokenHeaders(t, w)
	if len(w.Result().Cookies()) != 2 {
		t.Fatalf("sign-in set %d cookies", len(w.Result().Cookies()))
	}
}

func TestLogoutRevokesABoundSession(t *testing.T) {
	for _, use := range []string{"refresh", "access"} {
		t.Run(use, func(t *testing.T) {
			f := newBoundFixture(t)
			token := f.refresh
			if use == "access" {
				token = f.access
			}
			r := httptest.NewRequest(http.MethodPost, "/v1/logout", nil)
			r.Header.Set("Authorization", "DPoP "+token)
			r.Header.Set("DPoP", f.key.Proof(http.MethodPost, "/v1/logout", ""))
			r.Header.Set(TokenTransportHeader, "bearer")
			w := httptest.NewRecorder()
			Logout(f.database)(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("logout = %d %s", w.Code, w.Body.String())
			}
			if w.Header().Get(SessionEndedHeader) != "1" || len(w.Result().Cookies()) != 0 {
				t.Fatal("a header client should be told in a header, not cookies")
			}
			after := httptest.NewRecorder()
			RefreshSession(f.database)(after, refreshRequest(f.refresh, f.key))
			if after.Code != http.StatusUnauthorized {
				t.Fatalf("refresh after logout = %d", after.Code)
			}
			if user, _ := accounts.SessionUserID(boundRequest(http.MethodGet, "/v1/me", f.access, f.key)); user != "" {
				t.Fatal("the access token outlived the logout")
			}
		})
	}
}

func TestPasswordRulesAreEnforcedOnTheServer(t *testing.T) {
	for password, ok := range map[string]bool{
		"short-1":                false,
		"ALLCAPS-PASSWORD":       false,
		"nospecialcharacter":     false,
		"lower-and-special":      true,
		"correct horse battery":  true,
		strings.Repeat("a-", 37): false,
	} {
		if err := accounts.ValidateNewPassword(password); (err == nil) != ok {
			t.Fatalf("%q: %v, want accepted=%v", password, err, ok)
		}
	}
}
