package app

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/misty-org/misty-server/internal/platform/db"
	"github.com/misty-org/misty-server/test/testkit"
	"github.com/misty-org/misty-server/test/testkit/apitest"
)

var desktopTransport = apitest.Header{"Origin": "", "X-Misty-Token-Transport": "bearer", "X-Misty-Platform": "macos",
	"X-Misty-App-Version": "0.2.0", "X-Misty-Device-Name": "Ana%27s%20Studio"}

func signInWithKey(t *testing.T, s *apitest.Server, person *apitest.Person) *apitest.Person {
	t.Helper()
	device := s.Anonymous()
	signedIn := device.Do(http.MethodPost, "/v1/login", map[string]string{"email": person.Email, "password": apitest.Password},
		desktopTransport).Want(http.StatusOK)
	device.ID, device.Email = person.ID, person.Email
	device.Token = signedIn.Header().Get("X-Misty-Access-Token")
	if device.Token == "" || signedIn.Header().Get("X-Misty-Refresh-Token") == "" {
		t.Fatalf("no tokens: %v", signedIn.Header())
	}
	return device
}

func refreshOf(t *testing.T, person *apitest.Person) string {
	t.Helper()
	signedIn := person.Do(http.MethodPost, "/v1/login", map[string]string{"email": person.Email, "password": apitest.Password},
		desktopTransport).Want(http.StatusOK)
	person.Token = signedIn.Header().Get("X-Misty-Access-Token")
	return signedIn.Header().Get("X-Misty-Refresh-Token")
}

func dpopError(t *testing.T, response apitest.Response, code string) {
	t.Helper()
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Header().Get("WWW-Authenticate"), `error="`+code+`"`) {
		t.Fatalf("want 401 %s, got %d %q %s", code, response.Code, response.Header().Get("WWW-Authenticate"), response.Body.String())
	}
}

func TestSignInBindsTheSessionToTheDevicesKey(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	noKey := s.Anonymous()
	noKey.Key = nil
	missing := noKey.Do(http.MethodPost, "/v1/login", map[string]string{"email": ana.Email, "password": apitest.Password}, desktopTransport)
	if missing.Want(http.StatusBadRequest).Map()["code"] != "dpop_required" {
		t.Fatalf("sign-in with no proof = %s", missing.Body.String())
	}
	device := signInWithKey(t, s, ana)
	var listed struct {
		Sessions []db.AccountSession `json:"sessions"`
	}
	device.Do(http.MethodGet, "/v1/me/sessions", nil).Want(http.StatusOK).Decode(&listed)
	found := false
	for _, session := range listed.Sessions {
		if session.Current {
			found = session.Client == "desktop" && session.Platform == "macos" && session.AppVersion == "0.2.0" &&
				session.Name == "Misty on Ana's Studio" && !session.SecondFactor && session.ExpiresAt.After(time.Now().Add(29*24*time.Hour))
		}
	}
	if !found {
		t.Fatalf("sessions = %#v", listed.Sessions)
	}
	path := "/v1/me/sessions"
	proof := device.Key.Proof(http.MethodGet, path, device.Token)
	device.Do(http.MethodGet, path, nil, apitest.Header{"DPoP": proof}).Want(http.StatusOK)
	dpopError(t, device.Do(http.MethodGet, path, nil, apitest.Header{"DPoP": proof}), "invalid_dpop_proof")
	thief := s.Anonymous()
	thief.Token = device.Token
	dpopError(t, thief.Do(http.MethodGet, path, nil), "invalid_dpop_proof")
	dpopError(t, device.Do(http.MethodGet, path, nil, apitest.Header{"Authorization": "Bearer " + device.Token}), "invalid_dpop_proof")
	dpopError(t, device.Do(http.MethodGet, path, nil, apitest.Header{"DPoP": ""}), "invalid_dpop_proof")
	wrongAddress := device.Key.Sign(testkit.ProofClaims{Method: http.MethodGet, URL: "https://elsewhere.test" + path, AccessToken: device.Token})
	dpopError(t, device.Do(http.MethodGet, path, nil, apitest.Header{"DPoP": wrongAddress}), "invalid_dpop_proof")
	wrongMethod := device.Key.Sign(testkit.ProofClaims{Method: http.MethodPost, URL: testkit.ProofURL(path), AccessToken: device.Token})
	dpopError(t, device.Do(http.MethodGet, path, nil, apitest.Header{"DPoP": wrongMethod}), "invalid_dpop_proof")
	stale := device.Key.Sign(testkit.ProofClaims{Method: http.MethodGet, URL: testkit.ProofURL(path), AccessToken: device.Token,
		IssuedAt: time.Now().Add(-5 * time.Minute)})
	asked := device.Do(http.MethodGet, path, nil, apitest.Header{"DPoP": stale})
	dpopError(t, asked, "use_dpop_nonce")
	nonce := asked.Header().Get("DPoP-Nonce")
	if nonce == "" {
		t.Fatal("no DPoP-Nonce came with use_dpop_nonce")
	}
	retried := device.Key.Sign(testkit.ProofClaims{Method: http.MethodGet, URL: testkit.ProofURL(path), AccessToken: device.Token,
		IssuedAt: time.Now().Add(-5 * time.Minute), Nonce: nonce})
	device.Do(http.MethodGet, path, nil, apitest.Header{"DPoP": retried}).Want(http.StatusOK)
}

func TestARefreshTokenUsedTwiceEndsTheSession(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	device := s.Anonymous()
	device.Email = ana.Email
	refresh := refreshOf(t, device)
	device.Token = refresh
	rotated := device.Do(http.MethodPost, "/v1/auth/refresh", nil, desktopTransport).Want(http.StatusNoContent)
	access := rotated.Header().Get("X-Misty-Access-Token")
	err := s.Database.WithRLSContext(context.Background(), db.ServiceRLSSettings(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE sessions SET refresh_rotated_at=now()-interval '10 minutes' WHERE user_id=$1`, ana.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	device.Token = refresh
	device.Do(http.MethodPost, "/v1/auth/refresh", nil, desktopTransport).Want(http.StatusUnauthorized)
	device.Token = access
	device.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)
	device.Token = rotated.Header().Get("X-Misty-Refresh-Token")
	device.Do(http.MethodPost, "/v1/auth/refresh", nil, desktopTransport).Want(http.StatusUnauthorized)
	sessions, err := s.Database.AccountSessions(context.Background(), ana.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range sessions {
		if session.Client == "desktop" {
			t.Fatalf("the reused session is still listed: %#v", sessions)
		}
	}
}

func TestSignOutOthersKeepsThisDeviceAndItsHost(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	laptop := signInWithKey(t, s, ana)
	phone := signInWithKey(t, s, ana)
	hostKey := testkit.NewProofKey()
	var host struct {
		SessionID    string `json:"session_id"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	laptop.Do(http.MethodPost, "/v1/me/sessions/host", map[string]string{"proof": laptop.Key.Proof(http.MethodPost, "/v1/me/sessions/host", "")}).
		Want(http.StatusBadRequest)
	laptop.Do(http.MethodPost, "/v1/me/sessions/host", map[string]string{"proof": "not-a-proof"}).Want(http.StatusUnauthorized)
	laptop.Do(http.MethodPost, "/v1/me/sessions/host", map[string]string{"proof": hostKey.Proof(http.MethodPost, "/v1/me/sessions/host", "")}).
		Want(http.StatusCreated).Decode(&host)
	if !strings.HasPrefix(host.SessionID, "ses_") || host.AccessToken == "" || host.RefreshToken == "" || host.ExpiresIn != 300 {
		t.Fatalf("host session = %#v", host)
	}
	agents := s.Anonymous()
	agents.Key, agents.Token = hostKey, host.AccessToken
	agents.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK)
	agents.Do(http.MethodPost, "/v1/me/sessions/host", map[string]string{"proof": testkit.NewProofKey().Proof(http.MethodPost, "/v1/me/sessions/host", "")}).
		Want(http.StatusConflict)
	agents.Token = host.RefreshToken
	refreshed := agents.Do(http.MethodPost, "/v1/auth/refresh", nil, desktopTransport).Want(http.StatusNoContent)
	agents.Token = refreshed.Header().Get("X-Misty-Access-Token")
	laptopAsHost := s.Anonymous()
	laptopAsHost.Key, laptopAsHost.Token = laptop.Key, host.AccessToken
	laptopAsHost.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)

	out := laptop.Do(http.MethodPost, "/v1/me/sessions/sign-out-others", nil).Want(http.StatusOK).Map()
	if out["signed_out"] != float64(2) {
		t.Fatalf("sign-out-others = %v", out)
	}
	phone.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)
	laptop.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK)
	agents.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusOK)

	laptop.Do(http.MethodPost, "/v1/logout", nil, desktopTransport).Want(http.StatusOK)
	agents.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)
	laptop.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)
}

func TestSigningOutOneSessionEndsItAtOnce(t *testing.T) {
	s := apitest.Start(t)
	ana := s.Person("ana")
	laptop := signInWithKey(t, s, ana)
	phone := signInWithKey(t, s, ana)
	var listed struct {
		Sessions []db.AccountSession `json:"sessions"`
	}
	phone.Do(http.MethodGet, "/v1/me/sessions", nil).Want(http.StatusOK).Decode(&listed)
	current := ""
	for _, session := range listed.Sessions {
		if session.Current {
			current = session.ID
		}
	}
	laptop.Do(http.MethodDelete, "/v1/me/sessions/"+current, nil).Want(http.StatusNoContent)
	phone.Do(http.MethodGet, "/v1/me", nil).Want(http.StatusUnauthorized)
	phone.Do(http.MethodPost, "/v1/realtime/tickets", nil).Want(http.StatusUnauthorized)
	laptop.Do(http.MethodPost, "/v1/rooms/tickets", nil).Want(http.StatusCreated)
}
